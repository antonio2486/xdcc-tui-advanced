package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	tea "github.com/charmbracelet/bubbletea"

	"xdcc-cli/results"
	"xdcc-cli/servers"
	"xdcc-cli/ui/theme"
	"xdcc-cli/xdcc"
)

// Download states (exact strings, docs/DESIGN-tui.md §3).
const (
	StateConnecting  = "connecting"
	StateWaiting     = "waiting"
	StateResuming    = "resuming"
	StateReceiving   = "receiving"
	StateCompleted   = "completed"
	StateAlreadyDone = "already downloaded"
	StateInterrupted = "interrupted"
	StateFailed      = "failed"
)

// TransferMsg carries one event of the download row ID.
type TransferMsg struct {
	ID    int
	Event xdcc.TransferEvent
	gen   int // start generation of the row; 0 = accept (events injected directly)
}

// DownloadInfo is a read-only view of a download row.
type DownloadInfo struct {
	ID       int
	Name     string
	Source   string // bot name
	State    string
	Position int64
	Size     int64
}

type transferStartedMsg struct {
	id     int
	gen    int
	events chan xdcc.TransferEvent
}

type quitTimeoutMsg struct{}

type download struct {
	id        int
	gen       int // bumps on every (re)start, so stale messages are ignored
	group     results.Group
	sourceN   int
	url       string
	bot       string
	network   string
	outDir    string // fixed at the first start, so resumes find the .part
	state     string
	pos, size int64
	cur, avg  float64
	err       string
	cancel    context.CancelFunc
	events    chan xdcc.TransferEvent
	switching bool

	// receiving time and bytes over all sessions, for the history
	recvSince time.Time
	startOff  int64
	recvDur   time.Duration
	got       int64
}

// done reports whether the row finished well: it leaves the list for the
// history.
func (d *download) done() bool {
	return d.state == StateCompleted || d.state == StateAlreadyDone
}

// nearestVisible returns i, or the closest row index that is not done.
func (d downloads) nearestVisible(i int) int {
	if len(d.items) == 0 {
		return 0
	}
	if i >= len(d.items) {
		i = len(d.items) - 1
	}
	for j := 0; j < len(d.items); j++ {
		for _, k := range []int{i - j, i + j} {
			if k >= 0 && k < len(d.items) && !d.items[k].done() {
				return k
			}
		}
	}
	return i
}

func (d *download) active() bool {
	switch d.state {
	case StateCompleted, StateAlreadyDone, StateInterrupted, StateFailed:
		return false
	}
	return true
}

type downloads struct {
	items         []*download
	cursor        int
	nextID        int
	switchFor     int // row whose new source is being picked (0 = none)
	confirmQuit   bool
	confirmDelete int // row whose partial data waits for delete confirmation
	quitting      bool
	cancelledAny  bool
	bar           progress.Model
}

func newDownloads() downloads {
	bar := progress.New(progress.WithGradient(string(theme.Accent.Dark), string(theme.Green.Dark)), progress.WithoutPercentage())
	bar.Width = 24
	return downloads{nextID: 1, bar: bar}
}

func (d downloads) byID(id int) *download {
	for _, x := range d.items {
		if x.id == id {
			return x
		}
	}
	return nil
}

func (d downloads) activeCount() int {
	n := 0
	for _, x := range d.items {
		if x.active() {
			n++
		}
	}
	return n
}

func (d downloads) anyActive() bool { return d.activeCount() > 0 }

func (d downloads) switchGroup() *results.Group {
	if x := d.byID(d.switchFor); x != nil {
		g := x.group
		return &g
	}
	return nil
}

func (d downloads) switchOldSource() string {
	if x := d.byID(d.switchFor); x != nil {
		return x.url
	}
	return ""
}

// Downloads returns the download rows in start order.
func (m Model) Downloads() []DownloadInfo {
	out := make([]DownloadInfo, 0, len(m.dl.items))
	for _, x := range m.dl.items {
		out = append(out, DownloadInfo{ID: x.id, Name: x.group.Name, Source: x.bot, State: x.state, Position: x.pos, Size: x.size})
	}
	return out
}

// CancelledAny reports whether some download was cancelled (Run uses it to
// give QUIT time to reach the servers).
func (m Model) CancelledAny() bool { return m.dl.cancelledAny }

// defaultStarter locks the target, then starts the transfer.
func defaultStarter() Starter {
	return func(cfg xdcc.Config) (xdcc.Transfer, error) {
		part, err := xdcc.AcquirePart(cfg.OutPath, xdcc.SafeFileName(cfg.ExpectedName))
		if err != nil {
			return nil, err
		}
		cfg.Part = part
		tr := xdcc.NewTransfer(cfg)
		if err := tr.Start(); err != nil {
			part.Release()
			return nil, err
		}
		return tr, nil
	}
}

// startDownload starts group g from source n, in a new row or, while
// switching source, in the row being switched.
func (m Model) startDownload(g results.Group, n int) (tea.Model, tea.Cmd) {
	src, err := g.Source(n)
	if err != nil {
		m.setStatus(err.Error(), true)
		return m, nil
	}
	u, err := xdcc.ParseURL(src.URL)
	if err != nil {
		m.setStatus(fmt.Sprintf("invalid source url %s: %v", src.URL, err), true)
		return m, nil
	}

	row := m.dl.byID(m.dl.switchFor)
	m.dl.switchFor = 0
	for _, x := range m.dl.items {
		if x != row && x.group.Name == g.Name && x.active() {
			m.setStatus(fmt.Sprintf("%q is already being downloaded", g.Name), true)
			m.screen = screenDownloads
			return m, nil
		}
	}
	if row == nil {
		// reuse a finished row of the same file, so each file has one row
		for _, x := range m.dl.items {
			if x.group.Name == g.Name {
				row = x
			}
		}
	}
	outDir := m.cfg.OutDir
	if row != nil && row.outDir != "" {
		outDir = row.outDir
	}
	// Free space check (asks before starting a file that does not fit).
	if skip := m.dir.spaceOK; !skip && outDir != "" {
		if need, free, ok := spaceNeeded(outDir, g); ok && need > free {
			if row != nil {
				m.dl.switchFor = row.id
			}
			gg := g
			m.dir.spaceGroup, m.dir.spaceN, m.dir.spaceNeed, m.dir.spaceFree = &gg, n, need, free
			return m, nil
		}
	}
	m.dir.spaceOK = false
	if row == nil {
		row = &download{id: m.dl.nextID}
		m.dl.nextID++
		m.dl.items = append(m.dl.items, row)
	}
	row.gen++
	row.outDir = outDir
	row.group, row.sourceN, row.url, row.bot, row.network = g, n, src.URL, u.UserName, u.Network
	row.state, row.err, row.switching = StateConnecting, "", false
	row.pos, row.size, row.cur, row.avg = 0, g.Size, 0, 0
	m.screen = screenDownloads
	for i, x := range m.dl.items {
		if x == row {
			m.dl.cursor = i
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	row.cancel = cancel
	cfg := xdcc.Config{
		File:         *u,
		OutPath:      outDir,
		SSLOnly:      m.cfg.SSLOnly,
		WaitForSend:  m.cfg.Wait,
		Ctx:          ctx,
		ExpectedName: g.Name,
	}
	if m.cfg.ServersPath != "" {
		if l, err := servers.Load(m.cfg.ServersPath); err == nil {
			cfg.Account = l.Get(u.Network).Account()
		}
	}
	// Reuse the pool connection of the network, starting it if needed (P-4).
	if m.cfg.Pool != nil {
		host := servers.Normalize(u.Network)
		if m.cfg.Pool.Session(host) == nil {
			srv := servers.Server{Host: host, Port: servers.DefaultPort, TLS: "auto", Autoconnect: true}
			if hh, p, err := splitHostPort(u.Network); err == nil {
				srv.Host, srv.Port = hh, p
			}
			if l := m.loadServers(); l != nil {
				if s := l.Get(host); s != nil {
					srv = *s
				}
			}
			m.cfg.Pool.Ensure(srv)
		}
		if sess := m.cfg.Pool.Session(host); sess != nil {
			cfg.Session = sess
		}
	}
	if cfg.WaitForSend == 0 {
		cfg.WaitForSend = xdcc.DefaultWaitForSend
	}
	start := m.cfg.Start
	if start == nil {
		start = defaultStarter()
	}
	id, gen := row.id, row.gen
	return m, tea.Batch(func() tea.Msg {
		tr, err := start(cfg)
		if err != nil {
			if ctx.Err() != nil {
				return TransferMsg{ID: id, gen: gen, Event: &xdcc.TransferInterruptedEvent{}}
			}
			return TransferMsg{ID: id, gen: gen, Event: &xdcc.TransferAbortedEvent{Error: err.Error()}}
		}
		return transferStartedMsg{id: id, gen: gen, events: tr.PollEvents()}
	}, m.spin.Tick)
}

// waitEvent reads one event of a download.
func waitEvent(id, gen int, ch chan xdcc.TransferEvent) tea.Cmd {
	return func() tea.Msg { return TransferMsg{ID: id, gen: gen, Event: <-ch} }
}

func isTerminal(e xdcc.TransferEvent) bool {
	switch e.(type) {
	case *xdcc.TransferCompletedEvent, *xdcc.TransferAbortedEvent, *xdcc.TransferInterruptedEvent:
		return true
	}
	return false
}

func (m Model) updateDownloads(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case transferStartedMsg:
		row := m.dl.byID(msg.id)
		if row == nil || row.gen != msg.gen {
			return m, nil
		}
		row.events = msg.events
		return m, waitEvent(row.id, row.gen, row.events)

	case TransferMsg:
		return m.onTransfer(msg)

	case quitTimeoutMsg:
		if m.dl.quitting {
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m Model) onTransfer(msg TransferMsg) (tea.Model, tea.Cmd) {
	row := m.dl.byID(msg.ID)
	if row == nil || !row.active() || (msg.gen != 0 && msg.gen != row.gen) {
		return m, nil // unknown, finished, or from a previous start of the row
	}
	switch ev := msg.Event.(type) {
	case *xdcc.TransferStateEvent:
		row.state = ev.State
	case *xdcc.TransferStartedEvent:
		row.state = StateReceiving
		row.pos = ev.Offset
		row.recvSince, row.startOff = time.Now(), ev.Offset
		if ev.FileSize > 0 {
			row.size = ev.FileSize
		}
	case *xdcc.TransferProgessEvent:
		row.state = StateReceiving
		row.pos, row.cur, row.avg = ev.Position, ev.CurrentBps, ev.AvgBps
		if ev.FileSize > 0 {
			row.size = ev.FileSize
		}
	case *xdcc.TransferCompletedEvent:
		row.state = StateCompleted
		if ev.AlreadyDone {
			row.state = StateAlreadyDone
		}
		if row.size > 0 {
			row.pos = row.size
		}
	case *xdcc.TransferAbortedEvent:
		row.state, row.err = StateFailed, ev.Error
		if ev.Session != nil {
			row.pos = ev.Session.Position
		}
	case *xdcc.TransferInterruptedEvent:
		row.state = StateInterrupted
		if ev.Session != nil {
			row.pos = ev.Session.Position
		}
	}

	if !isTerminal(msg.Event) {
		if row.events == nil {
			return m, nil // event delivered directly (tests); nothing to chain
		}
		return m, waitEvent(row.id, row.gen, row.events)
	}

	// terminal
	row.events = nil
	if !row.recvSince.IsZero() {
		row.recvDur += time.Since(row.recvSince)
		if row.pos > row.startOff {
			row.got += row.pos - row.startOff
		}
		row.recvSince = time.Time{}
	}
	if row.state == StateCompleted {
		m.recordCompleted(row)
	}
	if row.done() && m.dl.cursor < len(m.dl.items) && m.dl.items[m.dl.cursor] == row {
		m.dl.cursor = m.dl.nearestVisible(m.dl.cursor)
	}
	if row.cancel != nil {
		row.cancel()
		row.cancel = nil
	}
	if m.dl.quitting {
		if !m.dl.anyActive() {
			return m, tea.Quit
		}
		return m, nil
	}
	if row.switching {
		row.switching = false
		m.dl.switchFor = row.id
		m.screen = screenSources
		m.srcCursor = 0
		if row.sourceN == 1 && len(row.group.Sources) > 1 {
			m.srcCursor = 1
		}
	}
	return m, nil
}

func (m Model) onDownloadsKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	var row *download
	if m.dl.cursor >= 0 && m.dl.cursor < len(m.dl.items) {
		row = m.dl.items[m.dl.cursor]
	}
	switch k.String() {
	case "up", "k":
		for i := m.dl.cursor - 1; i >= 0; i-- {
			if !m.dl.items[i].done() {
				m.dl.cursor = i
				break
			}
		}
	case "down", "j":
		for i := m.dl.cursor + 1; i < len(m.dl.items); i++ {
			if !m.dl.items[i].done() {
				m.dl.cursor = i
				break
			}
		}
	case "esc":
		m.screen = screenMain
	case "delete", "backspace":
		if row != nil && (row.state == StateInterrupted || row.state == StateFailed) {
			m.dl.confirmDelete = row.id
		} else if row != nil && row.active() {
			m.setStatus("interrupt the download first (x), then delete it", true)
		}
	case "x":
		if row != nil && row.active() && row.cancel != nil {
			row.cancel()
			m.dl.cancelledAny = true
		}
	case "s":
		if row == nil {
			return m, nil
		}
		if row.active() {
			if row.cancel != nil {
				row.switching = true
				row.cancel()
				m.dl.cancelledAny = true
			}
			return m, nil
		}
		if row.state == StateInterrupted || row.state == StateFailed {
			m.dl.switchFor = row.id
			m.screen = screenSources
			m.srcCursor = 0
		}
	case "r":
		if row != nil && (row.state == StateInterrupted || row.state == StateFailed) {
			m.dl.switchFor = row.id
			return m.startDownload(row.group, row.sourceN)
		}
	}
	return m, nil
}

func (m Model) onConfirmDelete(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	row := m.dl.byID(m.dl.confirmDelete)
	switch k.String() {
	case "y", "Y":
		m.dl.confirmDelete = 0
		if row != nil && !row.active() {
			m = m.deletePartial(row)
		}
	case "n", "N", "esc":
		m.dl.confirmDelete = 0
	}
	return m, nil
}

func (m Model) requestQuit() (tea.Model, tea.Cmd) {
	if !m.dl.anyActive() {
		return m, tea.Quit
	}
	m.dl.confirmQuit = true
	return m, nil
}

func (m Model) onConfirmQuit(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "y", "Y":
		m.dl.confirmQuit = false
		m.dl.quitting = true
		for _, x := range m.dl.items {
			if x.active() && x.cancel != nil {
				x.cancel()
				m.dl.cancelledAny = true
			}
		}
		if !m.dl.anyActive() {
			return m, tea.Quit
		}
		return m, tea.Tick(5*time.Second, func(time.Time) tea.Msg { return quitTimeoutMsg{} })
	case "n", "N", "esc":
		m.dl.confirmQuit = false
	}
	return m, nil
}

func (m Model) confirmView() string {
	n := m.dl.activeCount()
	return theme.Warn.Render(fmt.Sprintf("%d download(s) active: quit and keep the partial data? ", n)) +
		theme.AccentText.Render("y") + theme.Dim.Render("/") + theme.AccentText.Render("n")
}

func stateStyle(state string) func(...string) string {
	switch state {
	case StateCompleted, StateAlreadyDone:
		return theme.Good.Render
	case StateFailed:
		return theme.Bad.Render
	case StateInterrupted, StateResuming:
		return theme.Warn.Render
	case StateReceiving:
		return theme.AccentText.Render
	}
	return theme.Dim.Render
}

func (m Model) downloadsView(w int) string {
	var b strings.Builder
	b.WriteString("\n")
	visible := 0
	for _, x := range m.dl.items {
		if !x.done() {
			visible++
		}
	}
	if visible == 0 {
		msg := "No downloads yet: pick a file and press d."
		if len(m.dl.items) > 0 || len(m.hist) > 0 {
			msg = "No downloads in progress. Completed ones are in the history (h)."
		}
		b.WriteString(theme.Dim.Render(msg) + "\n")
		return b.String()
	}
	if m.dl.quitting {
		b.WriteString(theme.Warn.Render("Stopping downloads, keeping the partial data…") + "\n\n")
	}
	nameW := max(20, w-48)
	for i, x := range m.dl.items {
		if x.done() {
			continue // completed rows move to the history
		}
		marker := "  "
		if i == m.dl.cursor {
			marker = theme.AccentText.Render("▶ ")
		}
		name := truncate(x.group.Name, nameW)
		if i == m.dl.cursor {
			name = theme.Header.Render(name)
		}
		state := x.state
		if x.switching {
			state = "switching"
		}
		head := fmt.Sprintf("%s%s  %s  %s", marker, name, theme.Dim.Render(x.bot), stateStyle(x.state)(state))
		if x.active() && x.state != StateReceiving {
			head += " " + m.spin.View()
		}
		b.WriteString(head + "\n")

		var detail string
		switch {
		case x.size > 0:
			pct := float64(x.pos) / float64(x.size)
			detail = m.dl.bar.ViewAs(pct) + fmt.Sprintf(" %5.1f%%  %s/%s", pct*100, xdcc.FormatSize(x.pos), xdcc.FormatSize(x.size))
		case x.pos > 0:
			detail = xdcc.FormatSize(x.pos)
		}
		if x.state == StateReceiving {
			detail += theme.Dim.Render(fmt.Sprintf("  now %s/s · avg %s/s", xdcc.FormatSize(int64(x.cur)), xdcc.FormatSize(int64(x.avg))))
			if x.cur > 0 && x.size > 0 {
				eta := time.Duration(float64(x.size-x.pos) / x.cur * float64(time.Second)).Round(time.Second)
				detail += theme.Dim.Render(" · ETA " + eta.String())
			}
		}
		if x.err != "" {
			detail = theme.Bad.Render(truncate(x.err, w-4))
		}
		if detail != "" {
			b.WriteString("    " + detail + "\n")
		}
	}
	return b.String()
}

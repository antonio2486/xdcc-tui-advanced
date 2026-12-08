package ui

import (
	"fmt"
	"strings"
	"time"
	"xdcc-cli/history"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"xdcc-cli/results"
	"xdcc-cli/search"
	"xdcc-cli/servers"
	"xdcc-cli/ui/theme"
	"xdcc-cli/xdcc"
)

// Searcher runs a search (normally the CLI's provider aggregator).
type Searcher func(keywords []string) (*search.Result, error)

// Starter starts a transfer. The default acquires the .part lock, then runs
// xdcc.NewTransfer + Start, releasing the lock if Start fails.
type Starter func(cfg xdcc.Config) (xdcc.Transfer, error)

// Config configures the TUI.
type Config struct {
	OutDir      string
	ConfigPath  string // config.json; "" = the directory chosen with 'o' is not saved
	HistoryPath string // history.json; "" = the history is kept in memory only
	ResultsPath string // "" = do not save results
	SSLOnly     bool
	Wait        time.Duration
	ServersPath string   // servers.json; "" = no registered nicks, nothing saved
	Pool        PoolAPI  // connection pool; nil = each download connects itself
	Search      Searcher // required
	Start       Starter  // nil = default
}

// SearchResultMsg carries the result of the search with sequence number Seq.
type SearchResultMsg struct {
	Seq    int
	Result *search.Result
	Err    error
}

// logMsg is a logx line forwarded by Run.
type logMsg struct{ tag, line string }

type focus int

const (
	focusSearch focus = iota
	focusTable
	focusFilter
)

type screen int

const (
	screenMain screen = iota
	screenSources
	screenDownloads
	screenServers
	screenHistory
)

const logLines = 5

// Model is the TUI state. It uses value receivers (see docs/DESIGN-tui.md §3).
type Model struct {
	cfg Config

	input   textinput.Model
	filter  textinput.Model
	spin    spinner.Model
	focus   focus
	screen  screen
	width   int
	height  int
	showAll bool // full help

	seq       int    // last search started
	searching bool   // a search with seq is running
	query     string // query of the last search started
	search    *results.Search
	view      []results.Group // search.All filtered by the live filter
	cursor    int
	srcCursor int
	status    string // last error or notice
	statusBad bool

	logs []string

	dl  downloads
	srv serversState
	dir dirState

	hist       []history.Entry // completed downloads, oldest first
	histCursor int
	histBack   screen // screen to go back to from the history
}

// New creates the TUI model.
func New(cfg Config) Model {
	in := textinput.New()
	in.Prompt = "search: "
	in.Placeholder = "keywords, e.g. debian netinst"
	in.Cursor.SetMode(cursor.CursorStatic)
	in.Focus()

	f := textinput.New()
	f.Prompt = "filter: "
	f.Placeholder = "keywords"
	f.Cursor.SetMode(cursor.CursorStatic)

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = theme.AccentText

	m := Model{cfg: cfg, input: in, filter: f, spin: sp, width: 100, height: 30, dl: newDownloads()}
	if cfg.HistoryPath != "" {
		m.hist, _ = history.Load(cfg.HistoryPath)
	}
	// Show the last saved search, as the CLI IDs do. Focus stays on the field.
	if cfg.ResultsPath != "" {
		if saved, err := results.Load(cfg.ResultsPath); err == nil {
			m.search, m.query = saved, saved.Query
			m.input.SetValue(saved.Query)
			m.input.CursorEnd()
			m.applyFilter()
			m.setStatus(fmt.Sprintf("last search %q from %s: esc to browse it", saved.Query, saved.Time.Format("2006-01-02 15:04")), false)
		}
	}
	return m
}

// Screen returns "search", "sources", "downloads" or "confirm-quit".
func (m Model) Screen() string {
	if m.dl.confirmQuit {
		return "confirm-quit"
	}
	if m.dl.confirmDelete != 0 {
		return "confirm-delete-download"
	}
	if m.screen == screenHistory {
		return "history"
	}
	switch {
	case m.dir.editing:
		return "outdir"
	case m.dir.createDir != "":
		return "confirm-mkdir"
	case m.dir.spaceGroup != nil:
		return "confirm-space"
	}
	if m.screen == screenServers {
		switch {
		case m.srv.editing:
			return "server-edit"
		case m.srv.confirmDisc != "":
			return "confirm-disconnect"
		case m.srv.confirmDel != "":
			return "confirm-delete"
		}
		return "servers"
	}
	switch m.screen {
	case screenSources:
		return "sources"
	case screenDownloads:
		return "downloads"
	}
	return "search"
}

// Results returns the groups currently shown (after the live filter).
func (m Model) Results() []results.Group {
	return append([]results.Group(nil), m.view...)
}

func (m Model) textFocused() bool {
	if m.dir.editing {
		return true
	}
	if m.screen == screenServers {
		return m.srv.editing
	}
	return m.screen == screenMain && (m.focus == focusSearch || m.focus == focusFilter)
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case spinner.TickMsg:
		if !m.searching && !m.dl.anyActive() {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case SearchResultMsg:
		return m.onSearchResult(msg), nil

	case logMsg:
		line := msg.line
		if msg.tag != "" {
			line = "[" + msg.tag + "] " + line
		}
		m.logs = append(m.logs, time.Now().Format("15:04:05")+" "+line)
		if len(m.logs) > logLines {
			m.logs = m.logs[len(m.logs)-logLines:]
		}
		return m, nil

	case tea.KeyMsg:
		return m.onKey(msg)

	case poolEventMsg:
		if msg.closed || m.cfg.Pool == nil {
			return m, nil
		}
		return m, waitPoolEvent(m.cfg.Pool.Events())
	}
	return m.updateDownloads(msg)
}

func (m Model) onKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.dl.confirmQuit {
		return m.onConfirmQuit(k)
	}
	if k.Type == tea.KeyCtrlC {
		return m.requestQuit()
	}
	if m.dl.confirmDelete != 0 {
		return m.onConfirmDelete(k)
	}
	switch {
	case m.dir.editing:
		return m.onDirKey(k)
	case m.dir.createDir != "":
		return m.onCreateDirKey(k)
	case m.dir.spaceGroup != nil:
		return m.onSpaceKey(k)
	}
	if m.screen == screenServers {
		switch {
		case m.srv.editing:
			return m.onFormKey(k)
		case m.srv.confirmDisc != "" || m.srv.confirmDel != "":
			return m.onServerConfirm(k)
		}
	}
	if k.Type == tea.KeyShiftTab {
		// backwards: search -> servers -> downloads -> search
		m.dl.switchFor = 0
		switch m.screen {
		case screenServers:
			m.screen = screenDownloads
		case screenDownloads, screenHistory:
			m.screen = screenMain
		default:
			m.screen = screenServers
			if m.cfg.Pool == nil {
				m.screen = screenDownloads
			}
		}
		return m, nil
	}
	if k.Type == tea.KeyTab {
		// search -> downloads -> servers -> search
		m.dl.switchFor = 0
		switch m.screen {
		case screenDownloads, screenHistory:
			m.screen = screenServers
			if m.cfg.Pool == nil {
				m.screen = screenMain // no servers tab without a pool
			}
		case screenServers:
			m.screen = screenMain
		default:
			m.screen = screenDownloads
		}
		return m, nil
	}

	if m.textFocused() {
		return m.onTextKey(k)
	}

	switch k.String() {
	case "q":
		return m.requestQuit()
	case "?":
		m.showAll = !m.showAll
		return m, nil
	case "o":
		if m.screen != screenServers {
			m.openDirPrompt()
			return m, nil
		}
	case "h":
		if m.screen != screenServers && m.screen != screenHistory {
			return m.openHistory(), nil
		}
	}

	switch m.screen {
	case screenHistory:
		return m.onHistoryKey(k)
	case screenServers:
		return m.onServersKey(k)
	case screenSources:
		return m.onSourcesKey(k)
	case screenDownloads:
		return m.onDownloadsKey(k)
	}
	return m.onTableKey(k)
}

func (m Model) onTextKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.focus == focusSearch {
		switch k.Type {
		case tea.KeyEnter:
			return m.startSearch()
		case tea.KeyEsc:
			if m.search != nil {
				m.focus = focusTable
				m.input.Blur()
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd
	}

	// filter field
	switch k.Type {
	case tea.KeyEnter:
		m.focus = focusTable
		m.filter.Blur()
		return m, nil
	case tea.KeyEsc:
		m.filter.SetValue("")
		m.filter.Blur()
		m.focus = focusTable
		m.applyFilter()
		return m, nil
	}
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(k)
	m.applyFilter()
	return m, cmd
}

func (m Model) onTableKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "ctrl+f":
		m.focus = focusSearch
		m.input.Focus()
		return m, nil
	case "/":
		m.focus = focusFilter
		m.filter.Focus()
		return m, nil
	case "esc":
		if m.filter.Value() != "" {
			m.filter.SetValue("")
			m.applyFilter()
		}
		return m, nil
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.view)-1 {
			m.cursor++
		}
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.cursor = max(0, len(m.view)-1)
	case "enter":
		if len(m.view) > 0 {
			m.screen = screenSources
			m.srcCursor = 0
		}
	case "d":
		if g := m.selected(); g != nil {
			return m.startDownload(*g, 1)
		}
	}
	return m, nil
}

func (m Model) onSourcesKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	g := m.sourcesGroup()
	switch k.String() {
	case "esc":
		m.dl.switchFor = 0
		m.screen = screenMain
	case "up", "k":
		if m.srcCursor > 0 {
			m.srcCursor--
		}
	case "down", "j":
		if g != nil && m.srcCursor < len(g.Sources)-1 {
			m.srcCursor++
		}
	case "enter", "d":
		if g != nil {
			return m.startDownload(*g, m.srcCursor+1)
		}
	}
	return m, nil
}

func (m Model) selected() *results.Group {
	if m.cursor < 0 || m.cursor >= len(m.view) {
		return nil
	}
	g := m.view[m.cursor]
	return &g
}

// sourcesGroup is the group whose sources are shown: the one being switched,
// or the selected result.
func (m Model) sourcesGroup() *results.Group {
	if g := m.dl.switchGroup(); g != nil {
		return g
	}
	return m.selected()
}

func (m Model) startSearch() (tea.Model, tea.Cmd) {
	query := strings.TrimSpace(m.input.Value())
	if query == "" {
		return m, nil
	}
	m.seq++
	m.query = query
	m.searching = true
	m.status = ""
	m.focus = focusTable
	m.input.Blur()

	seq, fn, keywords := m.seq, m.cfg.Search, strings.Fields(query)
	run := func() tea.Msg {
		res, err := fn(keywords)
		return SearchResultMsg{Seq: seq, Result: res, Err: err}
	}
	return m, tea.Batch(run, m.spin.Tick)
}

func (m Model) onSearchResult(msg SearchResultMsg) Model {
	if msg.Seq != m.seq {
		return m // stale
	}
	m.searching = false
	if msg.Err != nil {
		m.setStatus("search failed: "+msg.Err.Error(), true)
		return m
	}
	if msg.Result == nil || len(msg.Result.Items) == 0 {
		m.setStatus(fmt.Sprintf("no results for %q", m.query), true)
		return m
	}
	hits := make([]results.Hit, 0, len(msg.Result.Items))
	for _, f := range msg.Result.Items {
		hits = append(hits, results.Hit{Name: f.Name, Size: f.Size, URL: f.URL.String(), Provider: f.Provider})
	}
	s := results.New(m.query, msg.Result.Truncated, hits)
	m.search = s
	m.filter.SetValue("")
	m.cursor = 0
	m.applyFilter()

	notice := fmt.Sprintf("%d files from %d results", len(s.All), len(hits))
	if s.Truncated {
		notice += " (a search engine hit its limit: use more specific keywords)"
	}
	if m.cfg.ServersPath != "" {
		if l, err := servers.Load(m.cfg.ServersPath); err == nil {
			nets := make([]string, 0, len(msg.Result.Items))
			for _, f := range msg.Result.Items {
				nets = append(nets, f.URL.Network)
			}
			l.MergeFromResults(nets, time.Now())
			servers.Save(m.cfg.ServersPath, l)
			m.ensureNetworks(l, nets)
		}
	} else if m.cfg.Pool != nil {
		nets := make([]string, 0, len(msg.Result.Items))
		for _, f := range msg.Result.Items {
			nets = append(nets, f.URL.Network)
		}
		m.ensureNetworks(nil, nets)
	}
	if m.cfg.ResultsPath != "" {
		if err := results.Save(m.cfg.ResultsPath, s); err != nil {
			m.setStatus("cannot save the results: "+err.Error(), true)
			return m
		}
	}
	m.setStatus(notice, s.Truncated)
	return m
}

func (m *Model) setStatus(s string, bad bool) {
	m.status, m.statusBad = s, bad
}

// applyFilter rebuilds the view from the live filter; it is never saved.
func (m *Model) applyFilter() {
	m.view = nil
	if m.search == nil {
		return
	}
	kw := strings.Fields(m.filter.Value())
	for _, g := range m.search.All {
		if len(kw) == 0 || search.MatchesAll(g.Name, kw) {
			m.view = append(m.view, g)
		}
	}
	if m.cursor >= len(m.view) {
		m.cursor = max(0, len(m.view)-1)
	}
}

// ---- view ----

func (m Model) View() string {
	w := m.width
	if w <= 0 {
		w = 100
	}
	var b strings.Builder

	title := theme.AccentText.Bold(true).Render("xdcc")
	tabs := m.tabs()
	b.WriteString(title + "  " + tabs + "\n")
	if d := m.dirLine(); d != "" {
		b.WriteString(d + "\n")
	}
	if m.dl.confirmDelete != 0 {
		b.WriteString("\n" + m.deleteConfirmView() + "\n\n" + m.helpView())
		return b.String()
	}
	if m.dirModal() {
		b.WriteString("\n" + m.dirView() + "\n\n" + m.helpView())
		return b.String()
	}

	if m.dl.confirmQuit {
		b.WriteString("\n" + m.confirmView() + "\n")
		return b.String()
	}

	switch m.screen {
	case screenSources:
		b.WriteString(m.sourcesView(w))
	case screenDownloads:
		b.WriteString(m.downloadsView(w))
	case screenServers:
		b.WriteString(m.serversView(w))
	case screenHistory:
		b.WriteString(m.historyView(w))
	default:
		b.WriteString(m.mainView(w))
	}

	if m.status != "" {
		st := theme.Dim
		if m.statusBad {
			st = theme.Warn
		}
		b.WriteString("\n" + st.Render(truncate(m.status, w)) + "\n")
	}
	if len(m.logs) > 0 && m.screen != screenServers {
		b.WriteString("\n")
		for _, l := range m.logs {
			b.WriteString(theme.Dim.Render(truncate(l, w)) + "\n")
		}
	}
	b.WriteString("\n" + m.helpView())
	return b.String()
}

func (m Model) tabs() string {
	tab := func(name string, on bool) string {
		if on {
			return theme.Header.Underline(true).Render(name)
		}
		return theme.Dim.Render(name)
	}
	dl := "downloads"
	if n := m.dl.activeCount(); n > 0 {
		dl = fmt.Sprintf("downloads (%d)", n)
	}
	srv := "servers"
	if m.cfg.Pool != nil {
		up := 0
		for _, s := range m.cfg.Pool.Sessions() {
			if s.State == "connected" || s.State == "identified" {
				up++
			}
		}
		srv = fmt.Sprintf("servers (%d up)", up)
	}
	return tab("search", m.screen == screenMain || m.screen == screenSources) + "  " + tab(dl, m.screen == screenDownloads) + "  " + tab(srv, m.screen == screenServers)
}

func (m Model) mainView(w int) string {
	var b strings.Builder
	b.WriteString("\n" + m.input.View())
	if m.searching {
		b.WriteString("  " + m.spin.View() + theme.Dim.Render(" searching"))
	}
	b.WriteString("\n")
	if m.focus == focusFilter || m.filter.Value() != "" {
		b.WriteString(m.filter.View() + "\n")
	}
	b.WriteString("\n")

	if m.search == nil {
		b.WriteString(theme.Dim.Render("Type some keywords and press enter.") + "\n")
		return b.String()
	}
	if len(m.view) == 0 {
		b.WriteString(theme.Dim.Render("No file matches the filter.") + "\n")
		return b.String()
	}

	nameW := max(20, w-30)
	header := fmt.Sprintf("  %-4s %-*s %9s %4s", "ID", nameW, "File", "Size", "Src")
	b.WriteString(theme.Header.Render(header) + "\n")

	start, end := window(m.cursor, len(m.view), m.listHeight())
	for i := start; i < end; i++ {
		g := &m.view[i]
		marker := "  "
		if i == m.cursor && m.focus == focusTable {
			marker = theme.AccentText.Render("▶ ")
		}
		id := theme.AccentText.Render(fmt.Sprintf("%-4s", results.FormatID(g.ID, len(m.search.All))))
		name := fmt.Sprintf("%-*s", nameW, truncate(g.Name, nameW))
		if i == m.cursor {
			name = theme.Header.Render(name)
		}
		size := fmt.Sprintf("%9s", GroupSize(g))
		switch {
		case g.Inconsistent && i == m.cursor:
			size = theme.Warn.Bold(true).Render(size)
		case g.Inconsistent:
			size = theme.Warn.Render(size)
		case i == m.cursor:
			size = theme.Header.Render(size)
		}
		src := theme.SourcesStyle(len(g.Sources)).Render(fmt.Sprintf("%4d", len(g.Sources)))
		b.WriteString(marker + id + " " + name + " " + size + " " + src + "\n")
	}
	if len(m.view) > end-start {
		b.WriteString(theme.Dim.Render(fmt.Sprintf("  %d-%d of %d", start+1, end, len(m.view))) + "\n")
	}
	return b.String()
}

func (m Model) sourcesView(w int) string {
	g := m.sourcesGroup()
	if g == nil {
		return "\n" + theme.Dim.Render("No file selected.") + "\n"
	}
	var b strings.Builder
	b.WriteString("\n" + theme.Header.Render(truncate(g.Name, w)) + "  " + theme.Dim.Render(GroupSize(g)) + "\n")
	if m.dl.switchFor != 0 {
		b.WriteString(theme.Warn.Render("Switching source: pick another bot, the download resumes from the partial file.") + "\n")
	}
	b.WriteString("\n")
	header := fmt.Sprintf("  %-3s %-22s %-14s %-18s %6s %9s  %s", "#", "Network", "Channel", "Bot", "Pack", "Size", "Engine")
	b.WriteString(theme.Header.Render(header) + "\n")
	old := m.dl.switchOldSource()
	for i, s := range g.Sources {
		network, channel, bot, pack := s.URL, "", "", ""
		if u, err := xdcc.ParseURL(s.URL); err == nil {
			network, channel, bot, pack = u.Network, u.Channel, u.UserName, fmt.Sprint(u.Slot)
		}
		marker := "  "
		if i == m.srcCursor {
			marker = theme.AccentText.Render("▶ ")
		}
		line := fmt.Sprintf("%-3d %-22s %-14s %-18s %6s %9s  %s", s.N, truncate(network, 22), truncate(channel, 14),
			truncate(bot, 18), pack, FormatSize(s.Size), s.Provider)
		switch {
		case s.URL == old:
			line = theme.Dim.Render(line + "  (current)")
		case i == m.srcCursor:
			line = theme.Header.Render(line)
		}
		b.WriteString(marker + line + "\n")
	}
	return b.String()
}

func (m Model) helpView() string {
	type kv struct{ k, v string }
	var keys []kv
	switch {
	case m.screen == screenMain && m.focus == focusSearch:
		keys = []kv{{"enter", "search"}, {"esc", "results"}, {"ctrl+c", "quit"}}
	case m.screen == screenMain && m.focus == focusFilter:
		keys = []kv{{"enter", "keep filter"}, {"esc", "clear filter"}}
	case m.screen == screenMain:
		keys = []kv{{"↑/↓", "move"}, {"enter", "sources"}, {"d", "download"}, {"/", "filter"}, {"ctrl+f", "new search"}, {"tab", "downloads"}, {"q", "quit"}}
	case m.screen == screenSources:
		keys = []kv{{"↑/↓", "move"}, {"enter/d", "download from this bot"}, {"esc", "back"}, {"q", "quit"}}
	case m.screen == screenDownloads:
		keys = []kv{{"↑/↓", "move"}, {"x", "interrupt"}, {"s", "switch source"}, {"r", "retry"}, {"del", "delete partial"}, {"h", "history"}, {"o", "download dir"}, {"tab/⇧tab", "switch tab"}, {"q", "quit"}}
	case m.screen == screenHistory:
		keys = []kv{{"↑/↓", "move"}, {"esc", "back"}, {"tab/⇧tab", "switch tab"}, {"q", "quit"}}
	case m.screen == screenServers && m.srv.editing:
		keys = []kv{{"tab", "next field"}, {"enter", "save"}, {"esc", "cancel"}}
	case m.screen == screenServers:
		keys = []kv{{"↑/↓", "move"}, {"c", "connect"}, {"x", "disconnect"}, {"r", "reconnect"}, {"e", "edit"}, {"n", "new"}, {"a", "autoconnect"}, {"del", "remove"}, {"enter", "messages of"}, {"tab", "search"}, {"q", "quit"}}
	}
	if !m.showAll && !m.textFocused() {
		keys = append(keys, kv{"?", "help"})
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, theme.AccentText.Render(k.k)+" "+theme.Dim.Render(k.v))
	}
	out := strings.Join(parts, theme.Dim.Render(" · "))
	if m.showAll {
		out += "\n\n" + theme.Dim.Render(fullHelp)
	}
	return out
}

const fullHelp = `Search: type keywords, enter. Results show one row per file; Src is the
number of bots (green 3+, yellow 2, grey 1). "~size*" = bots disagree on size.
enter on a file lists its bots; enter/d on a bot downloads from it.
Downloads: x interrupts (partial data kept), s switches to another bot and
resumes, r retries. Partial files: <name>.part in the output directory.`

func (m Model) listHeight() int {
	h := m.height - 12 - len(m.logs)
	if h < 5 {
		h = 5
	}
	return h
}

// window returns the visible range [start, end) keeping cursor in view.
func window(cursor, n, h int) (int, int) {
	if n <= h {
		return 0, n
	}
	start := cursor - h/2
	if start < 0 {
		start = 0
	}
	if start+h > n {
		start = n - h
	}
	return start, start + h
}

func truncate(s string, w int) string {
	if w <= 0 || lipgloss.Width(s) <= w {
		return s
	}
	r := []rune(s)
	if w <= 1 || len(r) <= 1 {
		return string(r[:1])
	}
	for len(r) > 0 && lipgloss.Width(string(r))+1 > w {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

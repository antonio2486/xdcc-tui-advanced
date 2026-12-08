package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"xdcc-cli/servers"
	"xdcc-cli/ui/theme"
	"xdcc-cli/xdcc"
)

// PoolAPI is the connection pool used by the TUI (xdcc.Pool implements it).
type PoolAPI interface {
	Ensure(s servers.Server)
	Connect(s servers.Server)
	Disconnect(host string)
	Session(host string) *xdcc.Session
	Sessions() []xdcc.SessionInfo
	Messages() []xdcc.ServerMsg
	Events() <-chan xdcc.PoolEvent
	Close()
}

// poolEventMsg carries one pool event; closed means Events() was closed.
type poolEventMsg struct {
	ev     xdcc.PoolEvent
	closed bool
}

func waitPoolEvent(ch <-chan xdcc.PoolEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		return poolEventMsg{ev: ev, closed: !ok}
	}
}

// Edit form fields (U-3).
const (
	fHost = iota
	fPort
	fTLS
	fNick
	fPassword
	fAuto
	nFields
)

var fieldLabels = [nFields]string{"host", "port", "tls (auto/on/off)", "nick", "password", "autoconnect (yes/no)"}

type serversState struct {
	cursor      int
	filter      string // host whose messages are shown ("" = all)
	editing     bool
	editHost    string // host being edited ("" = new server)
	fields      [nFields]textinput.Model
	field       int
	confirmDisc string // host waiting for disconnect confirmation
	confirmDel  string // host waiting for delete confirmation
}

// Init implements tea.Model: connect autoconnect servers and watch the pool.
func (m Model) Init() tea.Cmd {
	if m.cfg.Pool == nil {
		return nil
	}
	if l := m.loadServers(); l != nil {
		for _, s := range l.Sorted() {
			if s.Autoconnect {
				m.cfg.Pool.Ensure(s)
			}
		}
	}
	return waitPoolEvent(m.cfg.Pool.Events())
}

func (m Model) loadServers() *servers.List {
	if m.cfg.ServersPath == "" {
		return nil
	}
	l, err := servers.Load(m.cfg.ServersPath)
	if err != nil {
		return nil
	}
	return l
}

// ensureNetworks connects the autoconnect servers among the given networks.
func (m Model) ensureNetworks(l *servers.List, networks []string) {
	if m.cfg.Pool == nil {
		return
	}
	seen := map[string]bool{}
	for _, n := range networks {
		h := servers.Normalize(n)
		if seen[h] {
			continue
		}
		seen[h] = true
		if l != nil {
			if s := l.Get(h); s != nil {
				if s.Autoconnect {
					m.cfg.Pool.Ensure(*s)
				}
				continue
			}
		}
		host, port := h, servers.DefaultPort
		if hh, p, err := splitHostPort(n); err == nil {
			host, port = hh, p
		}
		m.cfg.Pool.Ensure(servers.Server{Host: host, Port: port, TLS: "auto", Autoconnect: true})
	}
}

func splitHostPort(n string) (string, int, error) {
	i := strings.LastIndex(n, ":")
	if i < 0 {
		return "", 0, fmt.Errorf("no port")
	}
	p, err := strconv.Atoi(n[i+1:])
	if err != nil {
		return "", 0, err
	}
	return servers.Normalize(n[:i]), p, nil
}

// serverRows merges the servers file (S-4 order) with the pool sessions.
func (m Model) serverRows() ([]xdcc.SessionInfo, []servers.Server) {
	var infos []xdcc.SessionInfo
	var entries []servers.Server
	byHost := map[string]xdcc.SessionInfo{}
	if m.cfg.Pool != nil {
		for _, s := range m.cfg.Pool.Sessions() {
			byHost[servers.Normalize(s.Host)] = s
		}
	}
	used := map[string]bool{}
	if l := m.loadServers(); l != nil {
		for _, s := range l.Sorted() {
			info, ok := byHost[s.Host]
			if !ok {
				info = xdcc.SessionInfo{Host: s.Host, Port: s.Port, State: xdcc.SessionDisconnected}
			}
			if info.Port == 0 {
				info.Port = s.Port
			}
			infos = append(infos, info)
			entries = append(entries, s)
			used[s.Host] = true
		}
	}
	if m.cfg.Pool != nil {
		for _, s := range m.cfg.Pool.Sessions() {
			h := servers.Normalize(s.Host)
			if !used[h] {
				infos = append(infos, s)
				entries = append(entries, servers.Server{Host: h, Port: s.Port, TLS: "auto", Autoconnect: true})
			}
		}
	}
	return infos, entries
}

// Servers returns the rows of the servers tab.
func (m Model) Servers() []xdcc.SessionInfo {
	infos, _ := m.serverRows()
	return infos
}

// ServerMessages returns the system messages of all servers.
func (m Model) ServerMessages() []xdcc.ServerMsg {
	if m.cfg.Pool == nil {
		return nil
	}
	return m.cfg.Pool.Messages()
}

func (m Model) selectedServer() (*servers.Server, bool) {
	_, entries := m.serverRows()
	if m.srv.cursor < 0 || m.srv.cursor >= len(entries) {
		return nil, false
	}
	s := entries[m.srv.cursor]
	return &s, true
}

// downloadsOn returns the active download rows on host.
func (m Model) downloadsOn(host string) []*download {
	var out []*download
	for _, x := range m.dl.items {
		if x.active() && servers.Normalize(x.network) == host {
			out = append(out, x)
		}
	}
	return out
}

func (m Model) saveServer(s servers.Server, oldHost string) error {
	if m.cfg.ServersPath == "" {
		return fmt.Errorf("no servers file")
	}
	l, err := servers.Load(m.cfg.ServersPath)
	if err != nil {
		return err
	}
	if oldHost != "" && servers.Normalize(oldHost) != servers.Normalize(s.Host) {
		l.Remove(oldHost)
	}
	l.Put(s)
	return servers.Save(m.cfg.ServersPath, l)
}

func (m Model) onServersKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.cfg.Pool == nil {
		return m, nil
	}
	infos, _ := m.serverRows()
	sel, ok := m.selectedServer()
	switch k.String() {
	case "up", "k":
		if m.srv.cursor > 0 {
			m.srv.cursor--
		}
	case "down", "j":
		if m.srv.cursor < len(infos)-1 {
			m.srv.cursor++
		}
	case "enter":
		if ok {
			m.srv.filter = sel.Host
		}
	case "esc":
		m.srv.filter = ""
	case "c", "r":
		if ok {
			m.cfg.Pool.Connect(*sel)
			m.setStatus("connecting to "+sel.Addr(), false)
		}
	case "x":
		if !ok {
			break
		}
		if len(m.downloadsOn(sel.Host)) > 0 {
			m.srv.confirmDisc = sel.Host
			break
		}
		m.cfg.Pool.Disconnect(sel.Host)
		m.setStatus("disconnected from "+sel.Host, false)
	case "a":
		if ok {
			sel.Autoconnect = !sel.Autoconnect
			if err := m.saveServer(*sel, ""); err != nil {
				m.setStatus("cannot save: "+err.Error(), true)
			} else {
				m.setStatus(fmt.Sprintf("autoconnect %s for %s", onOff(sel.Autoconnect), sel.Host), false)
			}
		}
	case "delete", "backspace":
		if ok {
			m.srv.confirmDel = sel.Host
		}
	case "e":
		if ok {
			m.openForm(sel)
		}
	case "n":
		m.openForm(nil)
	}
	return m, nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (m *Model) openForm(s *servers.Server) {
	for i := range m.srv.fields {
		f := textinput.New()
		f.Prompt = ""
		f.Cursor.SetMode(cursor.CursorStatic)
		f.CharLimit = 256
		m.srv.fields[i] = f
	}
	m.srv.fields[fHost].Placeholder = "irc.example.net"
	m.srv.fields[fPort].Placeholder = strconv.Itoa(servers.DefaultPort)
	m.srv.fields[fTLS].Placeholder = "auto"
	m.srv.fields[fNick].Placeholder = "random"
	m.srv.fields[fPassword].Placeholder = "none"
	m.srv.fields[fPassword].EchoMode = textinput.EchoPassword
	m.srv.fields[fPassword].EchoCharacter = '•'
	m.srv.fields[fAuto].Placeholder = "yes"
	m.srv.editHost = ""
	if s != nil {
		m.srv.editHost = s.Host
		m.srv.fields[fHost].SetValue(s.Host)
		m.srv.fields[fPort].SetValue(strconv.Itoa(s.Port))
		m.srv.fields[fTLS].SetValue(s.TLS)
		m.srv.fields[fNick].SetValue(s.Nick)
		if s.Password != "" {
			m.srv.fields[fPassword].Placeholder = "unchanged"
		}
		m.srv.fields[fAuto].SetValue(map[bool]string{true: "yes", false: "no"}[s.Autoconnect])
	}
	m.srv.field = 0
	m.srv.fields[0].Focus()
	m.srv.editing = true
}

func (m Model) onFormKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.Type {
	case tea.KeyEsc:
		m.srv.editing = false
		return m, nil
	case tea.KeyTab, tea.KeyDown, tea.KeyShiftTab, tea.KeyUp:
		m.srv.fields[m.srv.field].Blur()
		if k.Type == tea.KeyTab || k.Type == tea.KeyDown {
			m.srv.field = (m.srv.field + 1) % nFields
		} else {
			m.srv.field = (m.srv.field + nFields - 1) % nFields
		}
		m.srv.fields[m.srv.field].Focus()
		return m, nil
	case tea.KeyEnter:
		return m.submitForm()
	}
	var cmd tea.Cmd
	m.srv.fields[m.srv.field], cmd = m.srv.fields[m.srv.field].Update(k)
	return m, cmd
}

func (m Model) submitForm() (tea.Model, tea.Cmd) {
	v := func(i int) string { return strings.TrimSpace(m.srv.fields[i].Value()) }
	host := servers.Normalize(v(fHost))
	if host == "" {
		m.setStatus("the host is required", true)
		return m, nil
	}
	port := servers.DefaultPort
	if p := v(fPort); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			m.setStatus("invalid port "+p, true)
			return m, nil
		}
		port = n
	}
	tlsMode := strings.ToLower(v(fTLS))
	if tlsMode == "" {
		tlsMode = "auto"
	}
	if tlsMode != "auto" && tlsMode != "on" && tlsMode != "off" {
		m.setStatus("tls must be auto, on or off", true)
		return m, nil
	}
	auto := true
	switch strings.ToLower(v(fAuto)) {
	case "", "yes", "y", "true", "on":
	case "no", "n", "false", "off":
		auto = false
	default:
		m.setStatus("autoconnect must be yes or no", true)
		return m, nil
	}

	s := servers.Server{Host: host, Port: port, TLS: tlsMode, Nick: v(fNick), Password: m.srv.fields[fPassword].Value(), Autoconnect: auto}
	if l := m.loadServers(); l != nil && m.srv.editHost != "" {
		if old := l.Get(m.srv.editHost); old != nil {
			s.Uses, s.LastSeen = old.Uses, old.LastSeen
			if s.Password == "" {
				s.Password = old.Password // empty field keeps the password (U-3)
			}
		}
	}
	if err := m.saveServer(s, m.srv.editHost); err != nil {
		m.setStatus("cannot save: "+err.Error(), true)
		return m, nil
	}
	m.srv.editing = false
	if m.srv.editHost == "" {
		m.setStatus(fmt.Sprintf("added %s; press c to connect", s.Addr()), false)
	} else {
		m.setStatus(fmt.Sprintf("saved %s; press r to reconnect with the new settings", s.Addr()), false)
	}
	return m, nil
}

func (m Model) onServerConfirm(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	yes := k.String() == "y" || k.String() == "Y"
	no := k.String() == "n" || k.String() == "N" || k.Type == tea.KeyEsc
	switch {
	case m.srv.confirmDisc != "" && yes:
		host := m.srv.confirmDisc
		m.srv.confirmDisc = ""
		for _, x := range m.downloadsOn(host) {
			if x.cancel != nil {
				x.cancel()
				m.dl.cancelledAny = true
			}
		}
		m.cfg.Pool.Disconnect(host)
		m.setStatus("disconnected from "+host+"; partial downloads kept", false)
	case m.srv.confirmDel != "" && yes:
		host := m.srv.confirmDel
		m.srv.confirmDel = ""
		for _, x := range m.downloadsOn(host) {
			if x.cancel != nil {
				x.cancel()
				m.dl.cancelledAny = true
			}
		}
		if l := m.loadServers(); l != nil {
			l.Remove(host)
			if err := servers.Save(m.cfg.ServersPath, l); err != nil {
				m.setStatus("cannot save: "+err.Error(), true)
			}
		}
		m.cfg.Pool.Disconnect(host)
		if m.srv.cursor > 0 {
			m.srv.cursor--
		}
		m.setStatus("removed "+host, false)
	case no:
		m.srv.confirmDisc, m.srv.confirmDel = "", ""
	}
	return m, nil
}

func sessionStyle(state string) func(...string) string {
	switch state {
	case xdcc.SessionIdentified, xdcc.SessionConnected:
		return theme.Good.Render
	case xdcc.SessionFailed:
		return theme.Bad.Render
	case xdcc.SessionConnecting, xdcc.SessionIdentifying:
		return theme.Warn.Render
	}
	return theme.Dim.Render
}

func (m Model) serversView(w int) string {
	var b strings.Builder
	b.WriteString("\n")
	if m.cfg.Pool == nil {
		b.WriteString(theme.Dim.Render("No servers and no connections: the connection manager is off, so each download opens its own connection.") + "\n")
		return b.String()
	}
	if m.srv.editing {
		return b.String() + m.formView()
	}
	if m.srv.confirmDisc != "" {
		n := len(m.downloadsOn(m.srv.confirmDisc))
		b.WriteString(theme.Warn.Render(fmt.Sprintf("%d download(s) use %s: interrupt them (partial data kept) and disconnect? ", n, m.srv.confirmDisc)) +
			theme.AccentText.Render("y") + theme.Dim.Render("/") + theme.AccentText.Render("n") + "\n")
		return b.String()
	}
	if m.srv.confirmDel != "" {
		b.WriteString(theme.Warn.Render(fmt.Sprintf("Remove %s from the servers list and disconnect? ", m.srv.confirmDel)) +
			theme.AccentText.Render("y") + theme.Dim.Render("/") + theme.AccentText.Render("n") + "\n")
		return b.String()
	}

	infos, entries := m.serverRows()
	if len(infos) == 0 {
		b.WriteString(theme.Dim.Render("No servers yet: they are added by every search, or press n.") + "\n")
	} else {
		header := fmt.Sprintf("  %-32s %-12s %-16s %-4s %-8s %-3s %s", "Server", "State", "Nick", "Auth", "Up", "DL", "Auto")
		b.WriteString(theme.Header.Render(header) + "\n")
		for i, info := range infos {
			marker := "  "
			if i == m.srv.cursor {
				marker = theme.AccentText.Render("▶ ")
			}
			addr := fmt.Sprintf("%s:%d", info.Host, info.Port)
			auth := ""
			if info.Identified {
				auth = "yes"
			}
			up := ""
			if !info.Since.IsZero() {
				up = time.Since(info.Since).Round(time.Second).String()
			}
			auto := onOff(entries[i].Autoconnect)
			name := fmt.Sprintf("%-32s", truncate(addr, 32))
			if i == m.srv.cursor {
				name = theme.Header.Render(name)
			}
			line := marker + name + " " + sessionStyle(info.State)(fmt.Sprintf("%-12s", info.State)) +
				fmt.Sprintf(" %-16s %-4s %-8s %-3d %s", truncate(info.Nick, 16), auth, up, info.Downloads, auto)
			b.WriteString(line + "\n")
			if info.LastError != "" && (i == m.srv.cursor || info.State == xdcc.SessionFailed) {
				b.WriteString("    " + theme.Bad.Render(truncate(info.LastError, w-4)) + "\n")
			}
		}
	}

	// message panel (U-4)
	title := "Server messages (all servers)"
	if m.srv.filter != "" {
		title = "Server messages: " + m.srv.filter + " (esc: all)"
	}
	b.WriteString("\n" + theme.Header.Render(title) + "\n")
	var msgs []xdcc.ServerMsg
	for _, msg := range m.ServerMessages() {
		if m.srv.filter == "" || servers.Normalize(msg.Host) == m.srv.filter {
			msgs = append(msgs, msg)
		}
	}
	h := m.height - 14 - len(infos)
	if h < 6 {
		h = 6
	}
	if len(msgs) > h {
		msgs = msgs[len(msgs)-h:]
	}
	if len(msgs) == 0 {
		b.WriteString(theme.Dim.Render("  no messages") + "\n")
	}
	for _, msg := range msgs {
		line := fmt.Sprintf("%s %s %s", msg.Time.Format("15:04:05"), theme.AccentText.Render(msg.Host), msg.Text)
		b.WriteString(truncate(theme.HighlightLog(line), w) + "\n")
	}
	return b.String()
}

func (m Model) formView() string {
	var b strings.Builder
	title := "New server"
	if m.srv.editHost != "" {
		title = "Edit " + m.srv.editHost
	}
	b.WriteString(theme.Header.Render(title) + "\n\n")
	for i := range m.srv.fields {
		label := fmt.Sprintf("%-22s", fieldLabels[i])
		if i == m.srv.field {
			label = theme.AccentText.Render(label)
		} else {
			label = theme.Dim.Render(label)
		}
		b.WriteString("  " + label + " " + m.srv.fields[i].View() + "\n")
	}
	b.WriteString("\n" + theme.Dim.Render("Changes apply at the next (re)connect. The password is stored in the servers file (chmod 600).") + "\n")
	return b.String()
}

package ui

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"xdcc-cli/search"
	"xdcc-cli/servers"
	"xdcc-cli/xdcc"
)

type fakePool struct {
	mu           sync.Mutex
	ensured      []servers.Server
	connected    []servers.Server
	disconnected []string
	sessions     []xdcc.SessionInfo
	sessionObjs  map[string]*xdcc.Session
	messages     []xdcc.ServerMsg
	events       chan xdcc.PoolEvent
	closed       bool
}

func newFakePool() *fakePool {
	return &fakePool{
		sessionObjs: map[string]*xdcc.Session{},
		events:      make(chan xdcc.PoolEvent, 16),
	}
}

func (p *fakePool) Ensure(s servers.Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensured = append(p.ensured, s)
}

func (p *fakePool) Connect(s servers.Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.connected = append(p.connected, s)
}

func (p *fakePool) Disconnect(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disconnected = append(p.disconnected, host)
}

func (p *fakePool) Session(host string) *xdcc.Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionObjs[strings.ToLower(host)]
}

func (p *fakePool) Sessions() []xdcc.SessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]xdcc.SessionInfo(nil), p.sessions...)
}

func (p *fakePool) Messages() []xdcc.ServerMsg {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]xdcc.ServerMsg(nil), p.messages...)
}

func (p *fakePool) Events() <-chan xdcc.PoolEvent {
	return p.events
}

func (p *fakePool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.events)
	}
}

func saveTestServers(t *testing.T, list []servers.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "servers.json")
	if err := servers.Save(path, &servers.List{Version: 1, Servers: list}); err != nil {
		t.Fatalf("servers.Save: %v", err)
	}
	return path
}

func goToServersTab(t *testing.T, m Model) Model {
	t.Helper()
	for i := 0; i < 4 && m.Screen() != "servers"; i++ {
		m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	}
	if m.Screen() != "servers" {
		t.Fatalf("could not reach servers tab, stuck at %q", m.Screen())
	}
	return m
}

func TestServersInitEnsuresAutoconnectAndWatchesEvents(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	path := saveTestServers(t, []servers.Server{
		{Host: "irc.auto.net", Port: 6697, TLS: "auto", Autoconnect: true, Uses: 5},
		{Host: "irc.manual.net", Port: 6667, TLS: "off", Autoconnect: false, Uses: 2},
	})
	pool := newFakePool()

	m := New(Config{
		ServersPath: path,
		Pool:        pool,
		Search:      func(keywords []string) (*search.Result, error) { return &search.Result{}, nil },
	})

	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init() returned nil cmd, expected Events() watcher cmd")
	}

	if len(pool.ensured) != 1 || pool.ensured[0].Host != "irc.auto.net" {
		t.Fatalf("Init() Ensure calls = %+v, want only irc.auto.net", pool.ensured)
	}

	// Queue one PoolEvent and verify Init's cmd reads it without blocking.
	pool.events <- xdcc.PoolEvent{Host: "irc.auto.net"}
	msgs := execCmdWithTimeout(t, cmd)
	if len(msgs) == 0 {
		t.Fatal("Init() cmd did not yield a message when a PoolEvent was sent")
	}
}

func TestServersSearchMergesAndEnsuresNewNetworks(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	path := saveTestServers(t, nil)
	pool := newFakePool()
	fakeRes := sampleSearchResult(t)

	m := New(Config{
		ServersPath: path,
		Pool:        pool,
		Search:      func(keywords []string) (*search.Result, error) { return fakeRes, nil },
	})

	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	loaded, err := servers.Load(path)
	if err != nil {
		t.Fatalf("servers.Load: %v", err)
	}
	if loaded.Get("irc.example.net") == nil || loaded.Get("irc.other.org") == nil {
		t.Fatalf("merged servers = %+v, want irc.example.net and irc.other.org", loaded.Servers)
	}
	if loaded.Get("irc.example.net").Uses != 1 {
		t.Errorf("irc.example.net Uses = %d, want 1", loaded.Get("irc.example.net").Uses)
	}

	ensuredHosts := map[string]bool{}
	for _, s := range pool.ensured {
		ensuredHosts[strings.ToLower(s.Host)] = true
	}
	if !ensuredHosts["irc.example.net"] || !ensuredHosts["irc.other.org"] {
		t.Errorf("Ensure not called for merged networks: %+v", pool.ensured)
	}
}

func TestTabCyclesSearchDownloadsServers(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	pool := newFakePool()
	m := New(Config{
		Pool:   pool,
		Search: func(keywords []string) (*search.Result, error) { return &search.Result{}, nil },
	})

	if m.Screen() != "search" {
		t.Fatalf("initial Screen() = %q, want search", m.Screen())
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.Screen() != "downloads" {
		t.Fatalf("after 1st Tab: Screen() = %q, want downloads", m.Screen())
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.Screen() != "servers" {
		t.Fatalf("after 2nd Tab: Screen() = %q, want servers", m.Screen())
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.Screen() != "search" {
		t.Fatalf("after 3rd Tab: Screen() = %q, want search", m.Screen())
	}
}

func TestServersTabRowsAndView(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	path := saveTestServers(t, []servers.Server{
		{Host: "irc.alpha.net", Port: 6667, TLS: "auto", Autoconnect: true, Uses: 2},
		{Host: "irc.zeta.net", Port: 6697, TLS: "on", Autoconnect: true, Uses: 10},
	})
	pool := newFakePool()
	pool.sessions = []xdcc.SessionInfo{
		{Host: "irc.alpha.net", Port: 6667, State: "connected", Nick: "bob"},
		{Host: "irc.zeta.net", Port: 6697, State: "identified", Nick: "alice", Identified: true},
	}

	m := New(Config{
		ServersPath: path,
		Pool:        pool,
		Search:      func(keywords []string) (*search.Result, error) { return &search.Result{}, nil },
	})
	m = goToServersTab(t, m)

	if len(m.Servers()) != 2 {
		t.Fatalf("len(Servers()) = %d, want 2", len(m.Servers()))
	}

	view := m.View()
	for _, want := range []string{"irc.zeta.net:6697", "identified", "alice", "irc.alpha.net:6667", "connected", "bob"} {
		if !strings.Contains(view, want) {
			t.Errorf("servers View() missing %q:\n%s", want, view)
		}
	}
	// S-4 order: Uses desc (irc.zeta.net with 10 before irc.alpha.net with 2).
	if strings.Index(view, "irc.zeta.net") > strings.Index(view, "irc.alpha.net") {
		t.Errorf("expected irc.zeta.net (uses=10) before irc.alpha.net (uses=2) in View():\n%s", view)
	}
}

func TestServersTabKeysConnectReconnectDisconnectAutoconnectDelete(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	path := saveTestServers(t, []servers.Server{
		{Host: "irc.example.net", Port: 6697, TLS: "auto", Autoconnect: true, Uses: 5},
	})
	pool := newFakePool()
	pool.sessions = []xdcc.SessionInfo{
		{Host: "irc.example.net", Port: 6697, State: "connected", Nick: "alice"},
	}
	starter := &fakeStarter{}
	fakeRes := sampleSearchResult(t)

	m := New(Config{
		OutDir:      t.TempDir(),
		ServersPath: path,
		Pool:        pool,
		Search:      func(keywords []string) (*search.Result, error) { return fakeRes, nil },
		Start:       starter.Start,
	})
	m = goToServersTab(t, m)

	// 'c' -> Connect
	m, _ = sendKey(m, keyRunes("c"))
	if len(pool.connected) != 1 || pool.connected[0].Host != "irc.example.net" {
		t.Fatalf("after 'c': connected = %+v, want [irc.example.net]", pool.connected)
	}

	// 'r' -> Connect (reconnect)
	m, _ = sendKey(m, keyRunes("r"))
	if len(pool.connected) != 2 {
		t.Fatalf("after 'r': connected calls = %d, want 2", len(pool.connected))
	}

	// 'x' with no active downloads -> Disconnect directly.
	m, _ = sendKey(m, keyRunes("x"))
	if m.Screen() != "servers" {
		t.Fatalf("after 'x' with no downloads: Screen() = %q, want servers", m.Screen())
	}
	if len(pool.disconnected) != 1 || pool.disconnected[0] != "irc.example.net" {
		t.Fatalf("after 'x': disconnected = %v, want [irc.example.net]", pool.disconnected)
	}

	// 'a' -> toggles autoconnect and saves to ServersPath.
	m, _ = sendKey(m, keyRunes("a"))
	loaded, err := servers.Load(path)
	if err != nil {
		t.Fatalf("servers.Load: %v", err)
	}
	if loaded.Get("irc.example.net").Autoconnect != false {
		t.Errorf("after 'a': Autoconnect = true, want false")
	}

	// Start an active download on irc.example.net, then test 'x' confirmation.
	m = ensureScreen(m, "search")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)
	m, cmd = sendKey(m, keyRunes("d"))
	m, _ = runStartCmd(t, m, cmd)

	m = goToServersTab(t, m)
	m, _ = sendKey(m, keyRunes("x"))
	if m.Screen() != "confirm-disconnect" {
		t.Fatalf("after 'x' with active download: Screen() = %q, want confirm-disconnect", m.Screen())
	}

	// 'n' cancels disconnect.
	m, _ = sendKey(m, keyRunes("n"))
	if m.Screen() != "servers" {
		t.Fatalf("after 'n': Screen() = %q, want servers", m.Screen())
	}
	if starter.call(0).Ctx.Err() != nil {
		t.Fatal("'n' should not cancel active download Ctx")
	}
	if len(pool.disconnected) != 1 {
		t.Fatalf("'n' should not call Disconnect, got %v", pool.disconnected)
	}

	// 'x' then 'y' cancels active download Ctx and calls Disconnect.
	m, _ = sendKey(m, keyRunes("x"))
	m, _ = sendKey(m, keyRunes("y"))
	if starter.call(0).Ctx.Err() == nil {
		t.Fatal("'y' on confirm-disconnect did not cancel active download Ctx")
	}
	if len(pool.disconnected) != 2 {
		t.Fatalf("'y' on confirm-disconnect did not call Disconnect: %v", pool.disconnected)
	}

	// 'delete' -> confirm-delete, 'y' removes from file and calls Disconnect.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyDelete})
	if m.Screen() != "confirm-delete" {
		t.Fatalf("after Delete: Screen() = %q, want confirm-delete", m.Screen())
	}
	m, _ = sendKey(m, keyRunes("y"))
	loaded, err = servers.Load(path)
	if err != nil {
		t.Fatalf("servers.Load after delete: %v", err)
	}
	if loaded.Get("irc.example.net") != nil {
		t.Errorf("server still in file after delete: %+v", loaded.Servers)
	}
	if len(pool.disconnected) != 3 {
		t.Errorf("expected Disconnect on delete, got %v", pool.disconnected)
	}
}

func TestServersEditAndNewForm(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	path := saveTestServers(t, []servers.Server{
		{Host: "irc.example.net", Port: 6697, TLS: "auto", Nick: "alice", Password: "oldsecret", Autoconnect: true, Uses: 5},
	})
	pool := newFakePool()
	m := New(Config{
		ServersPath: path,
		Pool:        pool,
		Search:      func(keywords []string) (*search.Result, error) { return &search.Result{}, nil },
	})
	m = goToServersTab(t, m)

	// 'e' opens edit form; password must be masked in View().
	m, _ = sendKey(m, keyRunes("e"))
	if m.Screen() != "server-edit" {
		t.Fatalf("after 'e': Screen() = %q, want server-edit", m.Screen())
	}
	if strings.Contains(m.View(), "oldsecret") {
		t.Fatalf("clear-text password leaked in edit form View():\n%s", m.View())
	}

	// Typing 'q' in edit form must not quit (text context).
	_, qCmd := sendKey(m, keyRunes("q"))
	if hasQuitMsg(qCmd) {
		t.Fatal("typing 'q' in server-edit form must not quit")
	}

	// 'esc' cancels without saving.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.Screen() != "servers" {
		t.Fatalf("after Esc in edit form: Screen() = %q, want servers", m.Screen())
	}

	// 'e' then Enter without touching password keeps old password.
	m, _ = sendKey(m, keyRunes("e"))
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	loaded, err := servers.Load(path)
	if err != nil {
		t.Fatalf("servers.Load: %v", err)
	}
	if got := loaded.Get("irc.example.net").Password; got != "oldsecret" {
		t.Errorf("password after empty-password edit = %q, want %q", got, "oldsecret")
	}

	// 'n' opens empty form for a new server.
	m = goToServersTab(t, m)
	m, _ = sendKey(m, keyRunes("n"))
	if m.Screen() != "server-edit" {
		t.Fatalf("after 'n': Screen() = %q, want server-edit", m.Screen())
	}
	// Fields order per U-3: host, port, TLS, nick, password, autoconnect.
	m, _ = typeText(m, "irc.brandnew.org")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	m, _ = typeText(m, "6697")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	m, _ = typeText(m, "on")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	m, _ = typeText(m, "newuser")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	m, _ = typeText(m, "topsecret")

	if strings.Contains(m.View(), "topsecret") {
		t.Fatalf("new password leaked in edit form View():\n%s", m.View())
	}

	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	loaded, err = servers.Load(path)
	if err != nil {
		t.Fatalf("servers.Load after new server: %v", err)
	}
	ns := loaded.Get("irc.brandnew.org")
	if ns == nil {
		t.Fatalf("new server irc.brandnew.org not saved: %+v", loaded.Servers)
	}
	if ns.Nick != "newuser" || ns.Password != "topsecret" {
		t.Errorf("new server nick/password = %q/%q, want newuser/topsecret", ns.Nick, ns.Password)
	}
}

func TestServersMessagePanelAndFilter(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	path := saveTestServers(t, []servers.Server{
		{Host: "irc.alpha.net", Port: 6667, TLS: "auto", Autoconnect: true, Uses: 10},
		{Host: "irc.beta.net", Port: 6667, TLS: "auto", Autoconnect: true, Uses: 5},
	})
	pool := newFakePool()
	now := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	pool.messages = []xdcc.ServerMsg{
		{Time: now, Host: "irc.alpha.net", Text: "welcome alpha"},
		{Time: now, Host: "irc.beta.net", Text: "welcome beta"},
	}

	m := New(Config{
		ServersPath: path,
		Pool:        pool,
		Search:      func(keywords []string) (*search.Result, error) { return &search.Result{}, nil },
	})
	m = goToServersTab(t, m)

	if len(m.ServerMessages()) != 2 {
		t.Fatalf("len(ServerMessages()) = %d, want 2", len(m.ServerMessages()))
	}
	view := m.View()
	if !strings.Contains(view, "welcome alpha") || !strings.Contains(view, "welcome beta") {
		t.Fatalf("unfiltered View() missing messages:\n%s", view)
	}

	// Enter filters message panel to the selected server (irc.alpha.net).
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	filtered := m.View()
	if !strings.Contains(filtered, "welcome alpha") {
		t.Errorf("filtered View() missing alpha message:\n%s", filtered)
	}
	if strings.Contains(filtered, "welcome beta") {
		t.Errorf("filtered View() should hide beta message:\n%s", filtered)
	}

	// Esc shows all servers' messages again.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	all := m.View()
	if !strings.Contains(all, "welcome alpha") || !strings.Contains(all, "welcome beta") {
		t.Errorf("View() after Esc missing messages:\n%s", all)
	}
}

func TestDownloadWithPoolPassesSession(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	pool := newFakePool()
	sess := &xdcc.Session{}
	pool.sessionObjs["irc.example.net"] = sess

	starter := &fakeStarter{}
	fakeRes := sampleSearchResult(t)

	m := New(Config{
		OutDir: t.TempDir(),
		Pool:   pool,
		Search: func(keywords []string) (*search.Result, error) { return fakeRes, nil },
		Start:  starter.Start,
	})
	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	m, cmd = sendKey(m, keyRunes("d"))
	m, _ = runStartCmd(t, m, cmd)

	if starter.callCount() != 1 {
		t.Fatalf("Starter calls = %d, want 1", starter.callCount())
	}
	if starter.call(0).Session != sess {
		t.Errorf("Starter Config.Session = %p, want %p", starter.call(0).Session, sess)
	}
}

func TestServersTabWithNilPool(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	m := New(Config{
		Pool:   nil,
		Search: func(keywords []string) (*search.Result, error) { return &search.Result{}, nil },
	})
	m = goToServersTab(t, m)

	view := m.View()
	if strings.TrimSpace(view) == "" {
		t.Fatal("View() on servers tab with nil Pool returned empty string")
	}
	if !strings.Contains(strings.ToLower(view), "no connection") {
		t.Errorf("expected 'no connection' message when Pool==nil, got:\n%s", view)
	}
}

package xdcc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	irc "github.com/fluffle/goirc/client"

	"xdcc-cli/servers"
)

// Persistent per-network IRC sessions shared by downloads
// (docs/DESIGN-servers.md, P-1..P-7).

// Session states (exact strings, §3b).
const (
	SessionDisconnected = "disconnected"
	SessionConnecting   = "connecting"
	SessionConnected    = "connected"
	SessionIdentifying  = "identifying"
	SessionIdentified   = "identified"
	SessionFailed       = "failed"
)

const maxMessages = 500

// PoolConfig tunes the pool; zero values take the defaults.
type PoolConfig struct {
	Stagger         time.Duration   // default 2s
	MaxInFlight     int             // default 4
	Backoffs        []time.Duration // default 30s, 2m, 10m
	ConnectTimeout  time.Duration   // default 30s
	IdentifyTimeout time.Duration   // default 20s
}

func (c *PoolConfig) defaults() {
	if c.Stagger <= 0 {
		c.Stagger = 2 * time.Second
	}
	if c.MaxInFlight <= 0 {
		c.MaxInFlight = 4
	}
	if len(c.Backoffs) == 0 {
		c.Backoffs = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}
	}
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 60 * time.Second
	}
	if c.IdentifyTimeout <= 0 {
		c.IdentifyTimeout = 20 * time.Second
	}
}

// SessionInfo is a read-only view of a session.
type SessionInfo struct {
	Host, State, Nick, LastError string
	Port                         int
	Identified                   bool
	Since                        time.Time
	Downloads                    int
}

// ServerMsg is a system message from a server.
type ServerMsg struct {
	Time time.Time
	Host string
	Text string
}

// PoolEvent tells that something changed on Host (state or messages).
type PoolEvent struct{ Host string }

// Pool manages one Session per network.
type Pool struct {
	cfg PoolConfig

	mu       sync.Mutex
	sessions map[string]*Session
	msgs     []ServerMsg
	events   chan PoolEvent
	closed   bool

	queue     chan *Session
	inflight  chan struct{}
	stop      chan struct{}
	lastStart time.Time
}

// NewPool creates a pool and starts its connect scheduler.
func NewPool(cfg PoolConfig) *Pool {
	cfg.defaults()
	p := &Pool{
		cfg:      cfg,
		sessions: map[string]*Session{},
		events:   make(chan PoolEvent, 1024),
		queue:    make(chan *Session, 1024),
		inflight: make(chan struct{}, cfg.MaxInFlight),
		stop:     make(chan struct{}),
	}
	go p.scheduler()
	return p
}

// scheduler starts queued connects one Stagger apart, MaxInFlight at most.
func (p *Pool) scheduler() {
	var last time.Time
	for {
		var s *Session
		select {
		case s = <-p.queue:
		case <-p.stop:
			return
		}
		if wait := p.cfg.Stagger - time.Since(last); !last.IsZero() && wait > 0 {
			select {
			case <-time.After(wait):
			case <-p.stop:
				return
			}
		}
		select {
		case p.inflight <- struct{}{}:
		case <-p.stop:
			return
		}
		last = time.Now()
		go s.dial()
	}
}

func (p *Pool) enqueue(s *Session) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return
	}
	select {
	case p.queue <- s:
	default:
		go func() { p.queue <- s }()
	}
}

func (p *Pool) emit(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	select {
	case p.events <- PoolEvent{Host: host}:
	default:
	}
}

func (p *Pool) addMsg(host, text string) {
	text = StripFormatting(text)
	p.mu.Lock()
	p.msgs = append(p.msgs, ServerMsg{Time: time.Now(), Host: host, Text: text})
	if len(p.msgs) > maxMessages {
		p.msgs = append([]ServerMsg(nil), p.msgs[len(p.msgs)-maxMessages:]...)
	}
	p.mu.Unlock()
	p.emit(host)
}

// Ensure connects to s unless its session is already up, connecting,
// waiting to retry, stopped by the user, or failed for good.
func (p *Pool) Ensure(s servers.Server) {
	host := servers.Normalize(s.Host)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	sess, ok := p.sessions[host]
	if !ok {
		sess = newSession(p, s)
		p.sessions[host] = sess
	}
	p.mu.Unlock()

	sess.mu.Lock()
	sess.srv = s
	sess.srv.Host = host
	start := !ok || (sess.state == SessionDisconnected && !sess.userStopped)
	if start {
		sess.setStateLocked(SessionConnecting, "")
		sess.queued = true
	}
	sess.mu.Unlock()
	if start {
		p.emit(host)
		p.enqueue(sess)
	}
}

// Connect (re)connects now with the settings in s, also after a user
// disconnect or a failure.
func (p *Pool) Connect(s servers.Server) {
	host := servers.Normalize(s.Host)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	sess, ok := p.sessions[host]
	if !ok {
		sess = newSession(p, s)
		p.sessions[host] = sess
	}
	p.mu.Unlock()

	sess.mu.Lock()
	sess.srv = s
	sess.srv.Host = host
	sess.userStopped, sess.noRetry, sess.attempt = false, false, 0
	if sess.retryTimer != nil {
		sess.retryTimer.Stop()
	}
	old := sess.conn
	sess.gen++ // callbacks of the old connection are ignored from now on
	sess.conn = nil
	sess.setStateLocked(SessionConnecting, "")
	sess.queued = true
	sess.mu.Unlock()
	sess.loseTransfers()
	quitConn(old)
	p.emit(host)
	p.enqueue(sess)
}

// Disconnect closes the session; it does not reconnect until Connect.
func (p *Pool) Disconnect(host string) {
	sess := p.Session(host)
	if sess == nil {
		return
	}
	sess.mu.Lock()
	sess.userStopped = true
	if sess.retryTimer != nil {
		sess.retryTimer.Stop()
	}
	old := sess.conn
	sess.gen++
	sess.conn = nil
	sess.setStateLocked(SessionDisconnected, "")
	sess.mu.Unlock()
	sess.loseTransfers()
	quitConn(old)
	p.addMsg(sess.host(), "disconnected by the user")
}

// Session returns the session of host (host or host:port), or nil.
func (p *Pool) Session(host string) *Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessions[servers.Normalize(host)]
}

// Sessions returns the state of every session, sorted by host.
func (p *Pool) Sessions() []SessionInfo {
	p.mu.Lock()
	list := make([]*Session, 0, len(p.sessions))
	for _, s := range p.sessions {
		list = append(list, s)
	}
	p.mu.Unlock()
	out := make([]SessionInfo, 0, len(list))
	for _, s := range list {
		out = append(out, s.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// Messages returns the last system messages of all servers, oldest first.
func (p *Pool) Messages() []ServerMsg {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ServerMsg(nil), p.msgs...)
}

// Events reports changes; it is closed by Close.
func (p *Pool) Events() <-chan PoolEvent { return p.events }

// Close quits every session and closes Events.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	list := make([]*Session, 0, len(p.sessions))
	for _, s := range p.sessions {
		list = append(list, s)
	}
	close(p.events)
	close(p.stop)
	p.mu.Unlock()
	for _, s := range list {
		s.mu.Lock()
		s.userStopped = true
		if s.retryTimer != nil {
			s.retryTimer.Stop()
		}
		old := s.conn
		s.gen++
		s.conn = nil
		s.setStateLocked(SessionDisconnected, "")
		s.mu.Unlock()
		quitConn(old)
	}
}

func quitConn(c *irc.Conn) {
	if c == nil {
		return
	}
	go func() {
		if c.Connected() {
			c.Quit("bye")
		}
		time.Sleep(2 * time.Second)
		c.Close()
	}()
}

// ---------------------------------------------------------------------------
// Session

type chanState struct {
	joined  bool
	refs    int
	waiters []*XdccTransfer
}

// Session is one IRC connection to a network, shared by downloads.
type Session struct {
	pool *Pool

	mu          sync.Mutex
	srv         servers.Server
	conn        *irc.Conn
	gen         int
	state       string
	lastErr     string
	nick        string
	identified  bool
	since       time.Time
	attempt     int // consecutive failures, for the backoff
	tlsMode     int // remembered working mode for tls "auto" (-1 = unknown)
	userStopped bool
	noRetry     bool
	queued      bool
	retryTimer  *time.Timer
	identTimer  *time.Timer
	sasl        int  // saslNone/saslPending/saslDone for the current connection
	inflight    bool // holds a pool in-flight slot
	changed     chan struct{}
	transfers   map[string]*XdccTransfer // by lower-case bot nick
	channels    map[string]*chanState    // by lower-case channel
}

func newSession(p *Pool, s servers.Server) *Session {
	s.Host = servers.Normalize(s.Host)
	return &Session{
		pool: p, srv: s, state: SessionDisconnected, tlsMode: -1,
		changed:   make(chan struct{}),
		transfers: map[string]*XdccTransfer{},
		channels:  map[string]*chanState{},
	}
}

func (s *Session) host() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv.Host
}

// Info returns the current state of the session.
func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionInfo{
		Host: s.srv.Host, Port: s.srv.Port, State: s.state, Nick: s.nick, LastError: s.lastErr,
		Identified: s.identified, Since: s.since, Downloads: len(s.transfers),
	}
}

func (s *Session) setStateLocked(state, errText string) {
	s.state = state
	if errText != "" || state == SessionConnected || state == SessionIdentified || state == SessionConnecting {
		s.lastErr = errText
	}
	if state == SessionConnected || state == SessionIdentified {
		if s.since.IsZero() {
			s.since = time.Now()
		}
	} else if state != SessionIdentifying {
		s.since = time.Time{}
	}
	if state != SessionConnected && state != SessionIdentified && state != SessionIdentifying {
		s.nick, s.identified = "", false
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Session) setState(state, errText string) {
	s.mu.Lock()
	s.setStateLocked(state, errText)
	host := s.srv.Host
	s.mu.Unlock()
	s.pool.emit(host)
}

func (s *Session) ready() bool {
	return s.state == SessionConnected || s.state == SessionIdentified
}

// WaitReady blocks until the session can be used, it fails for good or is
// stopped, or ctx ends.
func (s *Session) WaitReady(ctx context.Context) error {
	for {
		s.mu.Lock()
		switch {
		case s.ready() && s.conn != nil:
			s.mu.Unlock()
			return nil
		case s.userStopped:
			s.mu.Unlock()
			return errors.New("the server was disconnected by the user")
		case s.noRetry:
			err := fmt.Errorf("the server connection failed: %s", s.lastErr)
			s.mu.Unlock()
			return err
		}
		ch := s.changed
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Session) releaseInflight() {
	s.mu.Lock()
	held := s.inflight
	s.inflight = false
	s.mu.Unlock()
	if held {
		<-s.pool.inflight
	}
}

// tlsModes returns the connection modes to try, in order.
type tlsMode struct {
	idx           int
	ssl, insecure bool
}

var allTLSModes = []tlsMode{{0, true, false}, {1, true, true}, {2, false, false}}

// tlsModes returns the connection modes to try, in order. In "auto" mode
// the usual plain-text ports (6660-6669) try plain text first, so a server
// that throttles connections does not see useless SSL attempts.
func (s *Session) tlsModes() []tlsMode {
	all := allTLSModes
	switch strings.ToLower(s.srv.TLS) {
	case "off":
		return all[2:]
	case "on":
		return all[:1]
	}
	if s.tlsMode >= 0 {
		return all[s.tlsMode : s.tlsMode+1]
	}
	if s.srv.Port >= 6660 && s.srv.Port <= 6669 {
		return []tlsMode{all[2], all[0], all[1]}
	}
	return all
}

// dial connects (trying the TLS modes) and waits for the welcome. It runs
// holding a pool in-flight slot, released on welcome or failure.
func (s *Session) dial() {
	s.mu.Lock()
	s.inflight = true
	s.queued = false
	if s.userStopped || s.pool.isClosed() {
		s.mu.Unlock()
		s.releaseInflight()
		return
	}
	modes := s.tlsModes()
	auto := strings.ToLower(s.srv.TLS) != "off" && strings.ToLower(s.srv.TLS) != "on" && s.tlsMode < 0
	srv := s.srv
	s.mu.Unlock()

	var lastErr error
	for _, m := range modes {
		s.mu.Lock()
		s.gen++
		gen := s.gen
		conn := s.newConn(srv, m.ssl, m.insecure, gen)
		s.conn = conn
		s.mu.Unlock()

		desc := "plain text"
		if m.ssl {
			desc = "SSL"
			if m.insecure {
				desc = "SSL without certificate verification"
			}
		}
		s.pool.addMsg(srv.Host, fmt.Sprintf("connecting to %s (%s)...", srv.Addr(), desc))
		err := connectWithTimeout(conn, s.pool.cfg.ConnectTimeout)
		if err == nil {
			if auto {
				s.mu.Lock()
				s.tlsMode = m.idx
				s.mu.Unlock()
			}
			s.awaitWelcome(gen)
			return
		}
		lastErr = err
		s.mu.Lock()
		stale := s.gen != gen
		if !stale {
			// a late connect of this attempt must not count as a drop
			s.conn = nil
			s.gen++
		}
		s.mu.Unlock()
		conn.Close()
		if stale {
			s.releaseInflight()
			return
		}
		s.pool.addMsg(srv.Host, fmt.Sprintf("%s connection failed: %v", desc, err))
	}
	s.releaseInflight()
	s.fail(fmt.Sprintf("cannot connect: %v", lastErr))
}

func (p *Pool) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func connectWithTimeout(conn *irc.Conn, d time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- conn.Connect() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		go func() {
			if <-done == nil {
				conn.Close()
			}
		}()
		return fmt.Errorf("timed out after %s", d)
	}
}

// awaitWelcome fails the attempt if the server does not welcome us in time.
func (s *Session) awaitWelcome(gen int) {
	time.AfterFunc(s.pool.cfg.ConnectTimeout, func() {
		s.mu.Lock()
		waiting := s.gen == gen && s.state == SessionConnecting
		conn := s.conn
		if waiting {
			s.conn = nil
			s.gen++
		}
		s.mu.Unlock()
		if waiting {
			s.releaseInflight()
			quitConn(conn)
			s.fail("no welcome from the server")
		}
	})
}

// fail marks the session failed and schedules a retry unless told not to.
func (s *Session) fail(reason string) {
	s.mu.Lock()
	if s.userStopped {
		s.mu.Unlock()
		return
	}
	s.setStateLocked(SessionFailed, reason)
	host := s.srv.Host
	retry := !s.noRetry
	var delay time.Duration
	if retry {
		b := s.pool.cfg.Backoffs
		i := s.attempt
		if i >= len(b) {
			i = len(b) - 1
		}
		delay = b[i]
		s.attempt++
		s.retryTimer = time.AfterFunc(delay, func() {
			s.mu.Lock()
			ok := s.state == SessionFailed && !s.userStopped && !s.noRetry && !s.queued
			if ok {
				s.setStateLocked(SessionConnecting, "")
				s.queued = true
			}
			s.mu.Unlock()
			if ok {
				s.pool.emit(host)
				s.pool.enqueue(s)
			}
		})
	}
	s.mu.Unlock()
	s.pool.emit(host)
	if retry {
		s.pool.addMsg(host, fmt.Sprintf("ERROR: %s; retrying in %s", reason, delay))
	} else {
		s.pool.addMsg(host, "ERROR: "+reason)
	}
	s.loseTransfers()
}

func (s *Session) newConn(srv servers.Server, ssl, insecure bool, gen int) *irc.Conn {
	nick := randomNick()
	if srv.Nick != "" {
		nick = srv.Nick
	}
	cfg := irc.NewConfig(nick)
	cfg.Server = net.JoinHostPort(srv.Host, strconv.Itoa(srv.Port))
	// Our own transport (TLS done by us), so "CAP REQ :sasl" goes out
	// before NICK/USER and the server waits for the SASL login.
	cfg.Proxy = sessionDialURL(srv.Host, ssl, insecure, srv.Nick != "" && srv.Password != "")
	cfg.NewNick = func(old string) string {
		n := randomNick()
		s.pool.addMsg(srv.Host, fmt.Sprintf("nick %s already in use, trying %s", old, n))
		return n
	}
	conn := irc.Client(cfg)
	s.install(conn, gen)
	return conn
}

// current reports whether gen is the live connection.
func (s *Session) current(gen int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen == gen
}

// install adds the session handlers to a new connection of generation gen.
func (s *Session) install(conn *irc.Conn, gen int) {
	on := func(name string, fn func(*irc.Conn, *irc.Line)) {
		conn.HandleFunc(name, func(c *irc.Conn, l *irc.Line) {
			if s.current(gen) {
				fn(c, l)
			}
		})
	}
	host := func() string { return s.host() }

	on(irc.CONNECTED, func(c *irc.Conn, l *irc.Line) { s.onWelcome(c, gen) })
	on(irc.DISCONNECTED, func(c *irc.Conn, l *irc.Line) { s.onDisconnected(gen) })
	on(irc.ERROR, func(c *irc.Conn, l *irc.Line) { s.pool.addMsg(host(), "server error: "+l.Text()) })
	on("900", func(c *irc.Conn, l *irc.Line) { s.identifyDone(true, "") })
	s.installSASL(on, gen)

	// Numerics: routed to downloads when they are about them (P-5).
	for code := 1; code < 600; code++ {
		c := fmt.Sprintf("%03d", code)
		if c == "433" || c == "900" {
			continue
		}
		on(c, func(conn *irc.Conn, l *irc.Line) { s.onNumeric(c, l) })
	}

	on(irc.JOIN, func(c *irc.Conn, l *irc.Line) {
		if l.Nick == c.Me().Nick && len(l.Args) > 0 {
			s.onChannelJoined(l.Args[0])
		}
	})
	on(irc.KICK, func(c *irc.Conn, l *irc.Line) {
		if len(l.Args) < 2 || l.Args[1] != c.Me().Nick {
			return
		}
		s.mu.Lock()
		delete(s.channels, strings.ToLower(l.Args[0]))
		s.mu.Unlock()
		for _, t := range s.byChannel(l.Args[0]) {
			t.onKick(c.Me().Nick, l)
		}
		s.pool.addMsg(host(), fmt.Sprintf("kicked from %s by %s: %s", l.Args[0], l.Nick, l.Text()))
	})
	private := func(kind string) func(*irc.Conn, *irc.Line) {
		return func(c *irc.Conn, l *irc.Line) {
			if l.Public() {
				return
			}
			from := l.Nick
			if from == "" {
				from = l.Src
			}
			if t := s.byBot(from); t != nil {
				t.onPrivate(kind, l)
				return
			}
			if strings.EqualFold(from, "NickServ") && kind == "notice" {
				s.onNickServ(l.Text())
			}
			who := from
			if who == "" || strings.Contains(who, ".") {
				who = "server"
			}
			s.pool.addMsg(host(), fmt.Sprintf("%s: %s", who, l.Text()))
		}
	}
	on(irc.NOTICE, private("notice"))
	on(irc.PRIVMSG, private("message"))
	on(irc.CTCP, func(c *irc.Conn, l *irc.Line) {
		if t := s.byBot(l.Nick); t != nil {
			t.onCTCP(l)
			return
		}
		if len(l.Args) > 0 {
			s.pool.addMsg(host(), fmt.Sprintf("CTCP %s from %s", l.Args[0], l.Nick))
		}
	})
}

func (s *Session) onWelcome(c *irc.Conn, gen int) {
	s.releaseInflight()
	s.mu.Lock()
	s.attempt = 0
	srv := s.srv
	identify := srv.Nick != "" && srv.Password != ""
	saslOK := s.sasl == saslDone
	s.sasl = saslNone
	if saslOK {
		identify = false
		s.setStateLocked(SessionIdentified, "")
		s.identified = true
	} else if identify {
		s.setStateLocked(SessionIdentifying, "")
		s.identTimer = time.AfterFunc(s.pool.cfg.IdentifyTimeout, func() {
			if s.current(gen) {
				s.identifyDone(false, "")
			}
		})
	} else {
		s.setStateLocked(SessionConnected, "")
	}
	s.nick = c.Me().Nick
	s.mu.Unlock()
	s.pool.emit(srv.Host)
	s.pool.addMsg(srv.Host, "connected as "+c.Me().Nick)
	if saslOK {
		s.pool.addMsg(srv.Host, "identified with SASL as "+srv.Nick)
	}
	if identify {
		if !strings.EqualFold(c.Me().Nick, srv.Nick) {
			s.pool.addMsg(srv.Host, fmt.Sprintf("WARNING: nick %s is in use, identifying as %s anyway", srv.Nick, srv.Nick))
		}
		// the password goes to NickServ only and is never recorded
		c.Privmsg("NickServ", "IDENTIFY "+srv.Nick+" "+srv.Password)
	}
}

func (s *Session) onNickServ(text string) {
	low := strings.ToLower(text)
	for _, k := range identifyOK {
		if strings.Contains(low, k) {
			s.identifyDone(true, "")
			return
		}
	}
	for _, k := range identifyFail {
		if strings.Contains(low, k) {
			s.identifyDone(false, text)
			return
		}
	}
}

// identifyDone ends the NickServ wait: ok, refused (refusal != ""), or
// timed out (neither).
func (s *Session) identifyDone(ok bool, refusal string) {
	s.mu.Lock()
	if s.state != SessionIdentifying {
		s.mu.Unlock()
		return
	}
	if s.identTimer != nil {
		s.identTimer.Stop()
	}
	host, nick := s.srv.Host, s.srv.Nick
	switch {
	case ok:
		s.setStateLocked(SessionIdentified, "")
		s.identified = true
		s.nick = s.connNickLocked()
	case refusal != "":
		s.noRetry = true
		conn := s.conn
		s.gen++
		s.conn = nil
		s.mu.Unlock()
		quitConn(conn)
		s.fail(fmt.Sprintf("NickServ refused the login for %s: %s", nick, refusal))
		return
	default:
		s.setStateLocked(SessionConnected, "")
		s.nick = s.connNickLocked()
	}
	s.mu.Unlock()
	s.pool.emit(host)
	switch {
	case ok:
		s.pool.addMsg(host, "identified with NickServ as "+nick)
	default:
		s.pool.addMsg(host, "WARNING: no answer from NickServ, continuing without identification")
	}
}

func (s *Session) connNickLocked() string {
	if s.conn != nil {
		return s.conn.Me().Nick
	}
	return s.nick
}

func (s *Session) onDisconnected(gen int) {
	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		return
	}
	s.conn = nil
	s.gen++
	s.channels = map[string]*chanState{}
	s.mu.Unlock()
	s.releaseInflight()
	s.fail("the connection to the server was lost")
}

// loseTransfers aborts downloads that still need IRC; receiving ones go on
// over DCC (P-6b).
func (s *Session) loseTransfers() {
	s.mu.Lock()
	list := make([]*XdccTransfer, 0, len(s.transfers))
	for _, t := range s.transfers {
		list = append(list, t)
	}
	s.channels = map[string]*chanState{}
	s.mu.Unlock()
	for _, t := range list {
		t.mu.Lock()
		st := t.state
		t.mu.Unlock()
		if st == stateRequesting || st == stateAwaitingAccept {
			t.abort("the connection to the server was lost")
		}
	}
}

func (s *Session) onNumeric(c string, l *irc.Line) {
	args := ""
	if len(l.Args) > 1 {
		args = strings.Join(l.Args[1:], " ")
	}
	switch c {
	case "401":
		if len(l.Args) > 1 {
			if t := s.byBot(l.Args[1]); t != nil {
				t.onNumeric(c, l)
				return
			}
		}
	case "403", "405", "471", "472", "473", "474", "475", "476", "477", "489", "520":
		if len(l.Args) > 1 {
			ts := s.byChannel(l.Args[1])
			s.mu.Lock()
			delete(s.channels, strings.ToLower(l.Args[1]))
			s.mu.Unlock()
			for _, t := range ts {
				t.onNumeric(c, l)
			}
			if len(ts) > 0 {
				s.pool.addMsg(s.host(), fmt.Sprintf("[%s] %s", c, args))
				return
			}
		}
	case "465":
		s.mu.Lock()
		s.noRetry = true
		conn := s.conn
		s.gen++
		s.conn = nil
		s.mu.Unlock()
		quitConn(conn)
		s.fail(fmt.Sprintf("banned from the server ([465] %s)", args))
		return
	}
	s.pool.addMsg(s.host(), fmt.Sprintf("[%s] %s", c, args))
}

func (s *Session) byBot(nick string) *XdccTransfer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transfers[strings.ToLower(nick)]
}

func (s *Session) byChannel(ch string) []*XdccTransfer {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*XdccTransfer
	for _, t := range s.transfers {
		if strings.EqualFold(t.url.Channel, ch) {
			out = append(out, t)
		}
	}
	return out
}

// register adds a download; one per bot (P-5).
func (s *Session) register(t *XdccTransfer) error {
	key := strings.ToLower(t.url.UserName)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.transfers[key]; busy {
		return fmt.Errorf("another download from %s is already running on %s: wait for it to end", t.url.UserName, s.srv.Host)
	}
	s.transfers[key] = t
	s.pool.emitLater(s.srv.Host)
	return nil
}

func (p *Pool) emitLater(host string) { go p.emit(host) }

// acquireChannel joins the channel for t, or notifies it at once if the
// session is already in it (P-6).
func (s *Session) acquireChannel(t *XdccTransfer) {
	key := strings.ToLower(t.url.Channel)
	s.mu.Lock()
	cs := s.channels[key]
	if cs == nil {
		cs = &chanState{}
		s.channels[key] = cs
	}
	cs.refs++
	if cs.joined {
		s.mu.Unlock()
		t.logf("already in %s", t.url.Channel)
		go t.onJoined()
		return
	}
	cs.waiters = append(cs.waiters, t)
	first := len(cs.waiters) == 1 && cs.refs == 1
	conn := s.conn
	s.mu.Unlock()
	if first && conn != nil {
		t.logf("joining %s", t.url.Channel)
		conn.Join(t.url.Channel)
	}
}

func (s *Session) onChannelJoined(ch string) {
	s.mu.Lock()
	cs := s.channels[strings.ToLower(ch)]
	if cs == nil {
		s.mu.Unlock()
		return
	}
	cs.joined = true
	waiters := cs.waiters
	cs.waiters = nil
	s.mu.Unlock()
	for _, t := range waiters {
		go t.onJoined()
	}
}

// release unregisters a finished download and parts the channel when no
// other download uses it.
func (s *Session) release(t *XdccTransfer) {
	key := strings.ToLower(t.url.UserName)
	ch := strings.ToLower(t.url.Channel)
	s.mu.Lock()
	if s.transfers[key] == t {
		delete(s.transfers, key)
	}
	var part bool
	if cs := s.channels[ch]; cs != nil {
		cs.refs--
		for i, w := range cs.waiters {
			if w == t {
				cs.waiters = append(cs.waiters[:i], cs.waiters[i+1:]...)
				break
			}
		}
		if cs.refs <= 0 {
			delete(s.channels, ch)
			part = cs.joined
		}
	}
	conn := s.conn
	host := s.srv.Host
	s.mu.Unlock()
	if part && conn != nil && conn.Connected() {
		conn.Part(t.url.Channel)
	}
	s.pool.emit(host)
}

// conn returns the live connection, or nil.
func (s *Session) liveConn() *irc.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

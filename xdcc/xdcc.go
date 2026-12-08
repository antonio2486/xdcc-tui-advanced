package xdcc

import (
	"xdcc-cli/accounts"

	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"xdcc-cli/logx"

	irc "github.com/fluffle/goirc/client"
)

const (
	nickPrefix         = "xdcc"
	defaultEventChSize = 1024
	maxConnAttempts    = 5
	dccDialTimeout     = 30 * time.Second
	dccIdleTimeout     = 2 * time.Minute
	downloadBufSize    = 64 * 1024
	progressInterval   = time.Second
	speedWindow        = 10 * time.Second
	DefaultWaitForSend = 15 * time.Minute
	DefaultWaitAccept  = 30 * time.Second
	SEND               = "SEND"
	ACCEPT             = "ACCEPT"
)

// ---------------------------------------------------------------------------
// XDCC request / response

type XdccSendReq struct {
	Slot int
}

func (send *XdccSendReq) String() string {
	return fmt.Sprintf("xdcc send #%d", send.Slot)
}

// XdccSendRes is the "DCC SEND" offer sent by the bot.
type XdccSendRes struct {
	FileName string
	IP       net.IP
	Port     int
	FileSize int64 // -1 if unknown
	Token    string
}

// Passive reports a reverse/passive DCC, where the bot waits for us to connect.
func (send *XdccSendRes) Passive() bool {
	return send.Port == 0 || send.Token != ""
}

// splitDCCName splits `"quoted name" rest` or `name rest`.
func splitDCCName(rest, text string) (string, string, error) {
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "\"") {
		end := strings.Index(rest[1:], "\"")
		if end < 0 {
			return "", "", fmt.Errorf("unterminated quoted file name: %q", text)
		}
		return rest[1 : end+1], rest[end+2:], nil
	}
	parts := strings.SplitN(rest, " ", 2)
	if len(parts) > 1 {
		return parts[0], parts[1], nil
	}
	return parts[0], "", nil
}

// dccVerb returns the first word of a DCC payload, upper-cased.
func dccVerb(text string) string {
	f := strings.Fields(text)
	if len(f) == 0 {
		return ""
	}
	return strings.ToUpper(f[0])
}

// parseDCCSend parses the text after "DCC", e.g.
//
//	SEND file.iso 3232235777 5000 123456
//	SEND "name with spaces.mkv" 3232235777 5000 123456
//	SEND file.iso 3232235777 0 123456 42   (passive DCC)
func parseDCCSend(text string) (*XdccSendRes, error) {
	text = strings.TrimSpace(text)
	if dccVerb(text) != SEND {
		return nil, fmt.Errorf("unsupported DCC request: %q", text)
	}
	name, rest, err := splitDCCName(text[len(SEND):], text)
	if err != nil {
		return nil, err
	}

	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return nil, fmt.Errorf("DCC SEND with missing parameters: %q", text)
	}

	res := &XdccSendRes{FileName: name, FileSize: -1}

	ip, err := parseDCCAddress(fields[0])
	if err != nil {
		return nil, err
	}
	res.IP = ip

	if res.Port, err = strconv.Atoi(fields[1]); err != nil {
		return nil, fmt.Errorf("invalid DCC port %q", fields[1])
	}
	if len(fields) >= 3 {
		if res.FileSize, err = strconv.ParseInt(fields[2], 10, 64); err != nil {
			return nil, fmt.Errorf("invalid DCC file size %q", fields[2])
		}
	}
	if len(fields) >= 4 {
		res.Token = fields[3]
	}
	return res, nil
}

// parseDCCAccept parses `ACCEPT <name> <port> <position>`.
func parseDCCAccept(text string) (name string, port int, pos int64, err error) {
	text = strings.TrimSpace(text)
	if dccVerb(text) != ACCEPT {
		return "", 0, 0, fmt.Errorf("not a DCC ACCEPT: %q", text)
	}
	name, rest, err := splitDCCName(text[len(ACCEPT):], text)
	if err != nil {
		return "", 0, 0, err
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return "", 0, 0, fmt.Errorf("DCC ACCEPT with missing parameters: %q", text)
	}
	if port, err = strconv.Atoi(fields[0]); err != nil {
		return "", 0, 0, fmt.Errorf("invalid DCC ACCEPT port %q", fields[0])
	}
	if pos, err = strconv.ParseInt(fields[1], 10, 64); err != nil {
		return "", 0, 0, fmt.Errorf("invalid DCC ACCEPT position %q", fields[1])
	}
	return name, port, pos, nil
}

// dccResumeArgs builds the argument of a CTCP "DCC RESUME" request, echoing
// the file name exactly as the bot sent it.
func dccResumeArgs(name string, port int, pos int64) string {
	if strings.ContainsAny(name, " \t") {
		name = "\"" + name + "\""
	}
	return fmt.Sprintf("RESUME %s %d %d", name, port, pos)
}

// dccAck is the classic DCC acknowledgement: the total position received,
// modulo 2^32, big endian.
func dccAck(buf []byte, position int64) {
	binary.BigEndian.PutUint32(buf, uint32(position&0xFFFFFFFF))
}

func parseDCCAddress(s string) (net.IP, error) {
	if n, err := strconv.ParseUint(s, 10, 32); err == nil {
		return net.IPv4(byte(n>>24), byte(n>>16), byte(n>>8), byte(n)), nil
	}
	if ip := net.ParseIP(s); ip != nil { // IPv6 or dotted IPv4
		return ip, nil
	}
	return nil, fmt.Errorf("invalid DCC address %q", s)
}

// SafeFileName prevents the bot from writing outside the download directory
// (e.g. "../../.bashrc").
func SafeFileName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "download.bin"
	}
	if strings.HasPrefix(name, ".") { // no hidden files
		name = "_" + name
	}
	return name
}

func safeFileName(name string) string { return SafeFileName(name) }

// ---------------------------------------------------------------------------
// Events sent to the caller. Completed, Aborted and Interrupted are terminal:
// exactly one of them is sent per transfer, and never dropped.

type TransferEvent interface{}

type TransferAbortedEvent struct {
	Error   string
	Session *SessionStats // nil if no data was transferred
}

type TransferStartedEvent struct {
	FileName string
	FilePath string
	FileSize int64
	Offset   int64 // > 0 when resuming
}

type TransferProgessEvent struct {
	Position   int64   // total bytes of the file on disk (offset + received)
	FileSize   int64   // -1 if unknown
	CurrentBps float64 // moving average over the last 10 s
	AvgBps     float64 // average of this session
}

type TransferCompletedEvent struct {
	FilePath    string
	AlreadyDone bool // the file was already complete, nothing was transferred
	Session     *SessionStats
}

// TransferStateEvent reports progress before data flows: "waiting" (joined,
// pack requested) or "resuming" (DCC RESUME sent). Optional, may be dropped.
type TransferStateEvent struct {
	State string
}

type TransferInterruptedEvent struct {
	Session *SessionStats // nil if interrupted before any DCC transfer
}

// SessionStats summarizes one session on a file.
type SessionStats struct {
	Source   string
	PartPath string
	Offset   int64 // position when the session started
	Bytes    int64 // bytes received in this session
	Position int64 // position when the session ended
	FileSize int64
	Elapsed  time.Duration
	AvgBps   float64
}

// ---------------------------------------------------------------------------
// Transfer

type Transfer interface {
	Start() error
	PollEvents() chan TransferEvent
}

type Config struct {
	File        IRCFile
	OutPath     string
	SSLOnly     bool
	WaitForSend time.Duration // max time to wait for the DCC SEND after the request
	WaitAccept  time.Duration // max time to wait for DCC ACCEPT after DCC RESUME

	// Ctx cancels the transfer cleanly (Ctrl+C, --for).
	Ctx context.Context
	// ExpectedName is the file name of the requested group ("" for raw URLs).
	// When set, a DCC SEND with a different name aborts the transfer.
	ExpectedName string
	// Part is the target, already locked by the caller (when ExpectedName is
	// known). If nil, the target is locked after the DCC SEND.
	Part *PartFile
	// Restart discards an existing .part and downloads from zero.
	Restart bool
	// Account, if set, is a registered nick: the transfer connects with it
	// and identifies with NickServ before joining the channel.
	Account *accounts.Account
	// IdentifyTimeout bounds the wait for NickServ (default 20s).
	IdentifyTimeout time.Duration
	// Session, if set, is a shared pool connection: the transfer uses it
	// instead of opening its own (docs/DESIGN-servers.md).
	Session *Session
}

func NewTransfer(c Config) Transfer {
	if c.WaitForSend <= 0 {
		c.WaitForSend = DefaultWaitForSend
	}
	if c.WaitAccept <= 0 {
		c.WaitAccept = DefaultWaitAccept
	}
	if c.Ctx == nil {
		c.Ctx = context.Background()
	}
	if c.Session != nil {
		return newSharedTransfer(c)
	}
	if c.SSLOnly {
		return newXdccTransfer(c, true, false)
	}
	return &retryTransfer{conf: c}
}

// retryTransfer tries, in order: verified SSL, unverified SSL, plain text.
type retryTransfer struct {
	*XdccTransfer
	conf Config
}

func (t *retryTransfer) Start() error {
	tag := t.conf.File.Tag()
	attempts := []struct {
		ssl, insecure bool
		desc          string
	}{
		{true, false, "SSL"},
		{true, true, "SSL without certificate verification"},
		{false, false, "plain text, NOT encrypted"},
	}
	var lastErr error
	for i, a := range attempts {
		tr := newXdccTransfer(t.conf, a.ssl, a.insecure)
		logx.Printf(tag, "connecting to %s (%s)...", tr.server(), a.desc)
		if err := tr.connect(); err != nil {
			lastErr = err
			if t.conf.Ctx.Err() != nil {
				return err
			}
			logx.Printf(tag, "%s connection failed: %v", a.desc, err)
			if i < len(attempts)-1 {
				logx.Printf(tag, "WARNING: falling back to a less secure connection (use --ssl-only to prevent this)")
			}
			continue
		}
		t.XdccTransfer = tr
		tr.watchContext()
		return nil
	}
	return lastErr
}

type transferState int

const (
	stateRequesting transferState = iota // connecting, joining, waiting for DCC SEND
	stateAwaitingAccept
	stateReceiving
	stateFinished
)

type XdccTransfer struct {
	conf   Config
	url    IRCFile
	tag    string
	conn   *irc.Conn
	events chan TransferEvent

	mu           sync.Mutex
	state        transferState
	connAttempts int
	requested    bool
	waitTimer    *time.Timer
	acceptTimer  *time.Timer
	part         *PartFile
	meta         *Sidecar
	pending      *XdccSendRes // offer waiting for DCC ACCEPT
	offset       int64
	identifying  bool
	identTimer   *time.Timer
	sess         *Session // shared connection (nil = own connection)
}

// newSharedTransfer creates a transfer that runs on a pool session.
func newSharedTransfer(c Config) *XdccTransfer {
	return &XdccTransfer{
		conf:   c,
		url:    c.File,
		tag:    c.File.Tag(),
		events: make(chan TransferEvent, defaultEventChSize),
		part:   c.Part,
		sess:   c.Session,
	}
}

// startShared waits for the session, registers and joins the channel.
func (t *XdccTransfer) startShared() error {
	s := t.sess
	t.logf("using the connection to %s", s.host())
	if err := s.WaitReady(t.conf.Ctx); err != nil {
		return err
	}
	if err := s.register(t); err != nil {
		return err
	}
	t.watchContext()
	s.acquireChannel(t)
	return nil
}

// privmsg and ctcp send on the transfer's own or shared connection.
func (t *XdccTransfer) privmsg(target, text string) {
	if c := t.ircConn(); c != nil {
		c.Privmsg(target, text)
	}
}

func (t *XdccTransfer) ctcp(target, verb string, args ...string) {
	if c := t.ircConn(); c != nil {
		c.Ctcp(target, verb, args...)
	}
}

func (t *XdccTransfer) ircConn() *irc.Conn {
	if t.sess != nil {
		return t.sess.liveConn()
	}
	return t.conn
}

func randomNick() string {
	return fmt.Sprintf("%s%05d", nickPrefix, rand.Intn(100000))
}

func newXdccTransfer(c Config, enableSSL bool, skipCertificateCheck bool) *XdccTransfer {
	file := c.File

	nick := randomNick()
	if c.Account != nil {
		nick = c.Account.Nick
	}
	config := irc.NewConfig(nick)
	config.SSL = enableSSL
	config.SSLConfig = &tls.Config{ServerName: hostOnly(file.Network), InsecureSkipVerify: skipCertificateCheck}
	config.Server = file.Network
	config.NewNick = func(old string) string {
		n := randomNick()
		logx.Printf(file.Tag(), "nick %s already in use, trying %s", old, n)
		return n
	}

	t := &XdccTransfer{
		conf:   c,
		url:    file,
		tag:    file.Tag(),
		conn:   irc.Client(config),
		events: make(chan TransferEvent, defaultEventChSize),
		part:   c.Part,
	}
	t.setupHandlers()
	return t
}

func (t *XdccTransfer) identifyTimeout() time.Duration {
	if t.conf.IdentifyTimeout > 0 {
		return t.conf.IdentifyTimeout
	}
	return 20 * time.Second
}

// endIdentify ends the NickServ wait; it reports whether it was still waiting.
func (t *XdccTransfer) endIdentify() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.identifying {
		return false
	}
	t.identifying = false
	if t.identTimer != nil {
		t.identTimer.Stop()
	}
	return true
}

func (t *XdccTransfer) join() {
	t.logf("joining %s", t.url.Channel)
	t.conn.Join(t.url.Channel)
}

// NickServ replies differ between services (Atheme, Anope, ...).
var (
	identifyOK = []string{"you are now identified", "password accepted", "you are now logged in",
		"you are now recognized", "you are already identified", "you are already logged in"}
	identifyFail = []string{"invalid password", "password incorrect", "incorrect password",
		"is not registered", "isn't registered", "authentication failed", "not a registered"}
)

func (t *XdccTransfer) onNickServ(text string) {
	low := strings.ToLower(text)
	for _, s := range identifyOK {
		if strings.Contains(low, s) {
			if t.endIdentify() {
				t.logf("identified with NickServ")
				t.join()
			}
			return
		}
	}
	for _, s := range identifyFail {
		if strings.Contains(low, s) {
			if t.endIdentify() {
				t.abort(fmt.Sprintf("NickServ refused the login for %s: %s (check the accounts file)", t.conf.Account.Nick, text))
			}
			return
		}
	}
}

func hostOnly(server string) string {
	if h, _, err := net.SplitHostPort(server); err == nil {
		return h
	}
	return server
}

func (t *XdccTransfer) server() string { return t.url.Network }

func (t *XdccTransfer) Start() error {
	if t.sess != nil {
		return t.startShared()
	}
	logx.Printf(t.tag, "connecting to %s (SSL only)...", t.server())
	if err := t.connect(); err != nil {
		return err
	}
	t.watchContext()
	return nil
}

// connect runs goirc's Connect (which takes no context) so that it can be
// abandoned when the context is cancelled.
func (t *XdccTransfer) connect() error {
	done := make(chan error, 1)
	go func() { done <- t.conn.Connect() }()
	select {
	case err := <-done:
		return err
	case <-t.conf.Ctx.Done():
		return t.conf.Ctx.Err()
	}
}

// watchContext interrupts the transfer when the context is cancelled. While
// receiving, the download loop handles it itself (it owns the file).
func (t *XdccTransfer) watchContext() {
	go func() {
		<-t.conf.Ctx.Done()
		t.mu.Lock()
		state := t.state
		t.mu.Unlock()
		if state == stateRequesting || state == stateAwaitingAccept {
			t.interrupt(nil)
		}
	}()
}

func (t *XdccTransfer) PollEvents() chan TransferEvent {
	return t.events
}

func (t *XdccTransfer) logf(format string, args ...interface{}) {
	logx.Printf(t.tag, format, args...)
}

// notifyEvent sends a progress event; it may be dropped if nobody reads.
func (t *XdccTransfer) notifyEvent(e TransferEvent) {
	select {
	case t.events <- e:
	default:
	}
}

// finish moves to the final state once; it returns false if already finished.
func (t *XdccTransfer) finish() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state == stateFinished {
		return false
	}
	t.state = stateFinished
	if t.waitTimer != nil {
		t.waitTimer.Stop()
	}
	if t.acceptTimer != nil {
		t.acceptTimer.Stop()
	}
	t.identifying = false
	if t.identTimer != nil {
		t.identTimer.Stop()
	}
	return true
}

// terminal sends a terminal event (blocking: it is never dropped) and quits IRC.
func (t *XdccTransfer) terminal(e TransferEvent) {
	t.quit()
	t.events <- e
}

// abort ends the transfer with an error (only once). The .part is kept.
func (t *XdccTransfer) abort(reason string) {
	t.abortWith(reason, nil)
}

func (t *XdccTransfer) abortWith(reason string, stats *SessionStats) {
	if !t.finish() {
		return
	}
	t.logf("ERROR: %s", reason)
	t.releasePart()
	t.terminal(&TransferAbortedEvent{Error: reason, Session: stats})
}

func (t *XdccTransfer) interrupt(stats *SessionStats) {
	if !t.finish() {
		return
	}
	if stats == nil {
		t.logf("interrupted before the transfer started")
	}
	t.releasePart()
	t.terminal(&TransferInterruptedEvent{Session: stats})
}

func (t *XdccTransfer) complete(ev *TransferCompletedEvent) {
	if !t.finish() {
		return
	}
	t.releasePart()
	t.terminal(ev)
}

func (t *XdccTransfer) releasePart() {
	t.mu.Lock()
	p := t.part
	t.mu.Unlock()
	if p != nil {
		p.Release()
	}
}

// quit closes the IRC connection without ever blocking the caller. The
// caller should leave a short time before exiting for QUIT to be flushed.
func (t *XdccTransfer) quit() {
	if t.sess != nil {
		t.sess.release(t)
		return
	}
	if t.conn.Connected() {
		go t.conn.Quit("bye")
	}
}

func (t *XdccTransfer) isFinished() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state == stateFinished
}

func (t *XdccTransfer) isBot(nick string) bool {
	return strings.EqualFold(nick, t.url.UserName)
}

// IRC numerics meaning we will never get the file.
var fatalNumerics = map[string]string{
	"401": "the bot is not online on this network (no such nick)",
	"403": "the channel does not exist",
	"405": "joined too many channels",
	"465": "you are banned from the server",
	"471": "the channel is full",
	"473": "the channel is invite-only (+i)",
	"474": "you are banned from the channel (+b)",
	"475": "the channel requires a key (+k)",
	"477": "the channel requires a nick registered with NickServ",
	"489": "the channel requires an SSL connection",
	"520": "the channel requires a registered nick or special privileges",
}

func (t *XdccTransfer) setupHandlers() {
	conn := t.conn
	channel := t.url.Channel

	conn.HandleFunc(irc.CONNECTED, func(conn *irc.Conn, line *irc.Line) {
		t.mu.Lock()
		t.connAttempts = 0
		t.mu.Unlock()
		if acc := t.conf.Account; acc != nil && acc.Password != "" {
			if !strings.EqualFold(conn.Me().Nick, acc.Nick) {
				t.logf("WARNING: nick %s is in use, connected as %s; identifying as %s anyway", acc.Nick, conn.Me().Nick, acc.Nick)
			}
			t.logf("connected as %s, identifying with NickServ", conn.Me().Nick)
			t.mu.Lock()
			t.identifying = true
			t.identTimer = time.AfterFunc(t.identifyTimeout(), func() {
				if t.endIdentify() {
					t.logf("WARNING: no answer from NickServ, joining %s anyway", channel)
					t.join()
				}
			})
			t.mu.Unlock()
			// the password is sent to NickServ only and never logged
			conn.Privmsg("NickServ", "IDENTIFY "+acc.Nick+" "+acc.Password)
			return
		}
		t.logf("connected as %s, joining %s", conn.Me().Nick, channel)
		conn.Join(channel)
	})

	// 900 RPL_LOGGEDIN: identified (many networks send it besides the notice)
	conn.HandleFunc("900", func(conn *irc.Conn, line *irc.Line) {
		if t.endIdentify() {
			t.logf("identified with NickServ")
			t.join()
		}
	})

	conn.HandleFunc(irc.ERROR, func(conn *irc.Conn, line *irc.Line) {
		t.logf("server error: %s", line.Text())
	})

	// Show every other error numeric (4xx/5xx).
	for code := 400; code < 600; code++ {
		c := strconv.Itoa(code)
		conn.HandleFunc(c, func(conn *irc.Conn, line *irc.Line) {
			if c == "433" { // nick in use: handled by NewNick
				return
			}
			t.onNumeric(c, line)
		})
	}

	conn.HandleFunc(irc.JOIN, func(conn *irc.Conn, line *irc.Line) {
		if line.Nick != conn.Me().Nick || !strings.EqualFold(line.Args[0], channel) {
			return
		}
		t.onJoined()
	})

	conn.HandleFunc(irc.KICK, func(conn *irc.Conn, line *irc.Line) { t.onKick(conn.Me().Nick, line) })
	conn.HandleFunc(irc.NOTICE, func(conn *irc.Conn, line *irc.Line) { t.onPrivate("notice", line) })
	conn.HandleFunc(irc.PRIVMSG, func(conn *irc.Conn, line *irc.Line) { t.onPrivate("message", line) })
	conn.HandleFunc(irc.CTCP, func(conn *irc.Conn, line *irc.Line) { t.onCTCP(line) })

	conn.HandleFunc(irc.DISCONNECTED, func(conn *irc.Conn, line *irc.Line) {
		if t.isFinished() {
			return
		}
		t.mu.Lock()
		t.connAttempts++
		n := t.connAttempts
		t.mu.Unlock()

		if n > maxConnAttempts {
			t.abort(fmt.Sprintf("disconnected from server, %d reconnection attempts failed", maxConnAttempts))
			return
		}
		go t.reconnect(n)
	})
}

// onNumeric handles an error numeric (4xx/5xx) about this transfer.
func (t *XdccTransfer) onNumeric(c string, line *irc.Line) {
	args := strings.Join(line.Args[1:], " ")
	if reason, fatal := fatalNumerics[c]; fatal {
		// 401 only matters when it is about the bot
		if c == "401" && (len(line.Args) < 2 || !t.isBot(line.Args[1])) {
			t.logf("server [%s]: %s", c, args)
			return
		}
		t.abort(fmt.Sprintf("%s (server [%s]: %s)", reason, c, args))
		return
	}
	t.logf("server [%s]: %s", c, args)
}

// onJoined requests the pack once the channel is joined.
func (t *XdccTransfer) onJoined() {
	channel := t.url.Channel
	t.mu.Lock()
	already := t.requested || t.state != stateRequesting
	t.requested = true
	t.mu.Unlock()
	if already {
		return
	}
	t.logf("joined %s, requesting pack #%[3]d from %[2]s", channel, t.url.UserName, t.url.Slot)
	t.notifyEvent(&TransferStateEvent{State: "waiting"})
	t.privmsg(t.url.UserName, (&XdccSendReq{Slot: t.url.Slot}).String())
	t.startWaitTimer()
}

// onKick aborts when we are kicked from the channel.
func (t *XdccTransfer) onKick(me string, line *irc.Line) {
	if len(line.Args) >= 2 && line.Args[1] == me {
		t.abort(fmt.Sprintf("kicked from %s by %s: %s", line.Args[0], line.Nick, line.Text()))
	}
}

// onPrivate shows a private message or notice (not sent to a channel).
func (t *XdccTransfer) onPrivate(kind string, line *irc.Line) {
	if line.Public() {
		return
	}
	from := line.Nick
	if from == "" {
		from = line.Src
	}
	if strings.EqualFold(from, "NickServ") && kind == "notice" {
		t.onNickServ(line.Text())
	}
	switch {
	case t.isBot(from):
		t.logf("BOT %s: %s", from, line.Text())
	case from == "" || strings.Contains(from, "."): // server notice
		t.logf("server: %s", line.Text())
	default:
		t.logf("%s from %s: %s", kind, from, line.Text())
	}
}

// onCTCP handles CTCP messages; DCC ones come from the bot.
func (t *XdccTransfer) onCTCP(line *irc.Line) {
	verb := line.Args[0]
	if verb != "DCC" {
		// VERSION and PING are answered automatically by the IRC library.
		t.logf("CTCP %s request from %s", verb, line.Nick)
		return
	}
	text := line.Args[len(line.Args)-1]
	if !t.isBot(line.Nick) {
		t.logf("ignoring DCC from %s (not the requested bot): %s", line.Nick, text)
		return
	}
	t.logf("from bot: DCC %s", text)

	t.mu.Lock()
	state := t.state
	t.mu.Unlock()

	switch dccVerb(text) {
	case SEND:
		if state != stateRequesting {
			t.logf("ignoring another DCC SEND: the transfer is already in progress")
			return
		}
		send, err := parseDCCSend(text)
		if err != nil {
			t.abort(err.Error())
			return
		}
		t.handleSend(send)
	case ACCEPT:
		if state != stateAwaitingAccept {
			t.logf("ignoring unexpected DCC ACCEPT")
			return
		}
		_, port, pos, err := parseDCCAccept(text)
		if err != nil {
			t.abort(err.Error())
			return
		}
		t.handleAccept(port, pos)
	default:
		t.logf("ignoring unsupported DCC request")
	}
}

// reconnect retries the connection. A failed Connect does not fire another
// DISCONNECTED, so further attempts are driven from here.
func (t *XdccTransfer) reconnect(attempt int) {
	for ; attempt <= maxConnAttempts; attempt++ {
		t.logf("disconnected from server, reconnecting %d/%d in 5 seconds...", attempt, maxConnAttempts)
		select {
		case <-time.After(5 * time.Second):
		case <-t.conf.Ctx.Done():
			return // watchContext handles the interrupt
		}
		if t.isFinished() {
			return
		}
		err := t.connect()
		if err == nil {
			return
		}
		if t.conf.Ctx.Err() != nil {
			return
		}
		t.logf("reconnection failed: %v", err)
		t.mu.Lock()
		t.connAttempts = attempt + 1
		t.mu.Unlock()
	}
	t.abort(fmt.Sprintf("disconnected from server, %d reconnection attempts failed", maxConnAttempts))
}

// startWaitTimer aborts the transfer if the bot does not send the file in time.
func (t *XdccTransfer) startWaitTimer() {
	wait := t.conf.WaitForSend
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.waitTimer != nil {
		return
	}
	t.waitTimer = time.AfterFunc(wait, func() {
		t.mu.Lock()
		waiting := t.state == stateRequesting
		t.mu.Unlock()
		if waiting {
			t.abort(fmt.Sprintf("the bot did not send the file within %s (see the bot messages above; use --wait to wait longer)", wait))
		}
	})
}

// handleSend decides, on the bot's offer, between a fresh download, a resume
// (DCC RESUME), "already complete" and refusal. See design doc §5.2-§5.3.
func (t *XdccTransfer) handleSend(send *XdccSendRes) {
	if send.Passive() {
		t.abort("the bot offered a passive/reverse DCC (port 0 or token), not supported yet")
		return
	}
	t.mu.Lock()
	if t.waitTimer != nil {
		t.waitTimer.Stop()
	}
	t.mu.Unlock()

	name := safeFileName(send.FileName)
	if name != send.FileName {
		t.logf("offered file name %q sanitized to %q", send.FileName, name)
	}
	if t.conf.ExpectedName != "" {
		expected := safeFileName(t.conf.ExpectedName)
		ext, ok := matchFileName(name, expected)
		if !ok {
			t.abort(fmt.Sprintf("the bot offers %q instead of %q: the index is probably outdated and the pack now holds another file", send.FileName, t.conf.ExpectedName))
			return
		}
		if name != expected+ext {
			t.logf("the bot names the file %q, keeping the indexed name %q", name, expected+ext)
		}
		name = expected
		t.mu.Lock()
		if t.part != nil {
			t.part.Ext = ext
		}
		t.mu.Unlock()
	}

	// Lock the target now if the caller could not do it before connecting.
	t.mu.Lock()
	part := t.part
	t.mu.Unlock()
	if part == nil {
		p, err := AcquirePart(t.conf.OutPath, name)
		if err != nil {
			t.abort(fmt.Sprintf("%s: %v", filepath.Join(t.conf.OutPath, name), err))
			return
		}
		t.mu.Lock()
		t.part = p
		t.mu.Unlock()
		part = p
	}

	// The final file already exists: only the DCC SEND size can tell.
	if fi, err := os.Stat(part.FinalPath()); err == nil {
		if send.FileSize > 0 && fi.Size() == send.FileSize {
			t.logf("%s is already downloaded (%s)", part.FinalPath(), formatSize(fi.Size()))
			os.Remove(part.LockPath())
			t.complete(&TransferCompletedEvent{FilePath: part.FinalPath(), AlreadyDone: true})
			return
		}
		t.abort(fmt.Sprintf("%s already exists with a different size (%s, the bot offers %s): refusing to overwrite it",
			part.FinalPath(), formatSize(fi.Size()), formatSize(send.FileSize)))
		return
	}

	if t.conf.Restart {
		if err := part.Discard(); err != nil {
			t.abort(fmt.Sprintf("cannot discard %s: %v", part.PartPath(), err))
			return
		}
		t.logf("--restart: discarded any previous partial download")
	}

	offset, meta, err := part.State()
	if err != nil {
		t.abort(fmt.Sprintf("%s: %v", part.PartPath(), err))
		return
	}

	if offset == 0 {
		meta = &Sidecar{FileName: name, ExpectedSize: send.FileSize, Created: time.Now()}
		if err := part.WriteMeta(meta); err != nil {
			t.abort(fmt.Sprintf("cannot write %s: %v", part.MetaPath(), err))
			return
		}
		t.startReceiving(send, meta, 0)
		return
	}

	// A partial download exists.
	switch {
	case send.FileSize <= 0:
		t.abort(fmt.Sprintf("the bot does not announce the file size, so %s cannot be resumed safely (use --restart)", part.PartPath()))
	case meta.ExpectedSize != send.FileSize:
		t.abort(fmt.Sprintf("size mismatch: the bot offers %d bytes but %s was started for %d bytes (a different file?); use another source or --restart",
			send.FileSize, part.PartPath(), meta.ExpectedSize))
	case offset > send.FileSize:
		t.abort(fmt.Sprintf("%s is larger (%d) than the file (%d): corrupted partial file, use --restart", part.PartPath(), offset, send.FileSize))
	case offset == send.FileSize:
		t.logf("%s is already complete, finalizing", part.PartPath())
		if err := part.Finalize(); err != nil {
			t.abort(err.Error())
			return
		}
		t.complete(&TransferCompletedEvent{FilePath: part.FinalPath()})
	default:
		t.mu.Lock()
		t.state = stateAwaitingAccept
		t.pending = send
		t.meta = meta
		t.offset = offset
		wait := t.conf.WaitAccept
		t.acceptTimer = time.AfterFunc(wait, func() {
			t.mu.Lock()
			waiting := t.state == stateAwaitingAccept
			t.mu.Unlock()
			if waiting {
				t.abort(fmt.Sprintf("the bot did not accept the resume within %s (bot does not support resume); %s is kept, try another source or --restart", wait, part.PartPath()))
			}
		})
		t.mu.Unlock()
		t.logf("resuming at %s of %s (%.1f%%): sending DCC RESUME", formatSize(offset), formatSize(send.FileSize), float64(offset)*100/float64(send.FileSize))
		t.notifyEvent(&TransferStateEvent{State: "resuming"})
		t.ctcp(t.url.UserName, "DCC", dccResumeArgs(send.FileName, send.Port, offset))
	}
}

// handleAccept continues a resume once the bot confirms the position. The
// name in the ACCEPT is not checked: some bots send a different one.
func (t *XdccTransfer) handleAccept(port int, pos int64) {
	t.mu.Lock()
	send, meta, offset := t.pending, t.meta, t.offset
	if t.acceptTimer != nil {
		t.acceptTimer.Stop()
	}
	t.mu.Unlock()
	if port != send.Port || pos != offset {
		t.abort(fmt.Sprintf("the bot accepted the resume with port %d at %d, expected port %d at %d (bot does not support resume correctly); the partial file is kept", port, pos, send.Port, offset))
		return
	}
	t.logf("the bot accepted the resume at %s", formatSize(pos))
	t.startReceiving(send, meta, offset)
}

func (t *XdccTransfer) startReceiving(send *XdccSendRes, meta *Sidecar, offset int64) {
	t.mu.Lock()
	if t.state == stateFinished {
		t.mu.Unlock()
		return
	}
	t.state = stateReceiving
	t.mu.Unlock()
	go t.download(send, meta, offset)
}

// speedMeter keeps (time, position) samples to compute a moving average.
type speedMeter struct {
	samples []speedSample
}

type speedSample struct {
	at  time.Time
	pos int64
}

func (m *speedMeter) add(at time.Time, pos int64) float64 {
	m.samples = append(m.samples, speedSample{at, pos})
	for len(m.samples) > 2 && at.Sub(m.samples[0].at) > speedWindow {
		m.samples = m.samples[1:]
	}
	first := m.samples[0]
	if d := at.Sub(first.at).Seconds(); d > 0 {
		return float64(pos-first.pos) / d
	}
	return 0
}

func (t *XdccTransfer) download(send *XdccSendRes, meta *Sidecar, offset int64) {
	part := t.part
	ctx := t.conf.Ctx
	started := time.Now()
	stats := &SessionStats{Source: t.url.String(), PartPath: part.PartPath(), Offset: offset, Position: offset, FileSize: send.FileSize}

	// record writes the session into the sidecar and fills in stats.
	record := func(result string) {
		stats.Elapsed = time.Since(started)
		if s := stats.Elapsed.Seconds(); s > 0 {
			stats.AvgBps = float64(stats.Bytes) / s
		}
		if result == "completed" {
			return // the sidecar is removed on completion
		}
		meta.Sessions = append(meta.Sessions, PartSession{
			Source: stats.Source, Started: started, Ended: time.Now(),
			StartOffset: offset, Bytes: stats.Bytes, AvgBps: stats.AvgBps, Result: result,
		})
		if err := part.WriteMeta(meta); err != nil {
			t.logf("WARNING: cannot update %s: %v", part.MetaPath(), err)
		}
	}

	addr := net.JoinHostPort(send.IP.String(), strconv.Itoa(send.Port))
	t.logf("connecting to the bot at %s to receive %q (%s)", addr, part.Name, formatSize(send.FileSize))

	dialer := net.Dialer{Timeout: dccDialTimeout}
	dcc, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			t.interrupt(nil)
			return
		}
		t.abort(fmt.Sprintf("cannot connect to the bot at %s: %v", addr, err))
		return
	}
	defer dcc.Close()

	out, err := os.OpenFile(part.PartPath(), os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = out.Seek(offset, io.SeekStart)
	}
	if err != nil {
		t.abort(fmt.Sprintf("cannot open %s: %v", part.PartPath(), err))
		return
	}

	// Unblock Read on interrupt.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			dcc.SetReadDeadline(time.Unix(1, 0))
		case <-stopWatch:
		}
	}()

	t.notifyEvent(&TransferStartedEvent{FileName: part.Name, FilePath: part.PartPath(), FileSize: send.FileSize, Offset: offset})
	if offset > 0 {
		t.logf("download resumed: %s from %s", part.PartPath(), formatSize(offset))
	} else {
		t.logf("download started: %s", part.PartPath())
	}

	// closeOut flushes the data received so far to disk.
	closeOut := func() error {
		if err := out.Sync(); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}
	fail := func(msg string) {
		closeOut()
		record("failed")
		t.abortWith(fmt.Sprintf("%s after %s received (partial file kept: %s)", msg, formatSize(stats.Bytes), part.PartPath()), stats)
	}

	size := send.FileSize
	buf := make([]byte, downloadBufSize)
	ack := make([]byte, 4)
	meter := &speedMeter{}
	meter.add(started, offset)
	lastReport := started

	for size < 0 || stats.Position < size {
		// The interrupt watcher sets a past deadline; resetting the idle
		// deadline here could undo it, so re-check the context afterwards.
		dcc.SetReadDeadline(time.Now().Add(dccIdleTimeout))
		if ctx.Err() != nil {
			dcc.SetReadDeadline(time.Unix(1, 0))
		}
		n, rerr := dcc.Read(buf)
		if n > 0 {
			// Never write beyond the announced size.
			if size > 0 && stats.Position+int64(n) > size {
				n = int(size - stats.Position)
				rerr = errTooMuchData
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				fail("disk write error: " + werr.Error())
				return
			}
			stats.Position += int64(n)
			stats.Bytes += int64(n)

			dccAck(ack, stats.Position)
			dcc.SetWriteDeadline(time.Now().Add(dccIdleTimeout))
			dcc.Write(ack)

			if now := time.Now(); now.Sub(lastReport) >= progressInterval {
				cur := meter.add(now, stats.Position)
				avg := float64(stats.Bytes) / now.Sub(started).Seconds()
				t.notifyEvent(&TransferProgessEvent{Position: stats.Position, FileSize: size, CurrentBps: cur, AvgBps: avg})
				lastReport = now
			}
		}
		if rerr == nil {
			continue
		}
		if ctx.Err() != nil {
			if err := closeOut(); err != nil {
				t.logf("WARNING: cannot flush %s: %v", part.PartPath(), err)
			}
			record("interrupted")
			t.interrupt(stats)
			return
		}
		if rerr == io.EOF && size < 0 {
			break
		}
		var ne net.Error
		switch {
		case errors.Is(rerr, errTooMuchData):
			fail("the bot sent more data than announced")
		case errors.As(rerr, &ne) && ne.Timeout():
			fail(fmt.Sprintf("no data from the bot for %s", dccIdleTimeout))
		case rerr == io.EOF:
			fail("the bot closed the connection before the end")
		default:
			fail("connection to the bot lost: " + rerr.Error())
		}
		return
	}

	if err := closeOut(); err != nil {
		record("failed")
		t.abortWith(fmt.Sprintf("cannot flush %s: %v", part.PartPath(), err), stats)
		return
	}
	record("completed")
	if err := part.Finalize(); err != nil {
		t.abortWith(err.Error(), stats)
		return
	}
	t.complete(&TransferCompletedEvent{FilePath: part.FinalPath(), Session: stats})
}

var errTooMuchData = errors.New("too much data")

func formatSize(n int64) string {
	if n < 0 {
		return "unknown size"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// FormatSize is exported for use by the main command.
func FormatSize(n int64) string { return formatSize(n) }

func init() {
	rand.Seed(time.Now().UnixNano())
}

// normalizeName makes file names comparable: case, '_', '.' and runs of
// spaces are ignored, since indexes and bots often write them differently.
func normalizeName(s string) string {
	s = strings.ToLower(s)
	s = strings.NewReplacer("_", " ", ".", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// matchFileName reports whether the name offered by the bot is the indexed
// file. The index may omit the extension: in that case the bot's extension
// is returned so the final file keeps it.
func matchFileName(offered, expected string) (ext string, ok bool) {
	if normalizeName(offered) == normalizeName(expected) {
		return "", true
	}
	ext = filepath.Ext(offered)
	if ext != "" && !strings.EqualFold(filepath.Ext(expected), ext) &&
		normalizeName(strings.TrimSuffix(offered, ext)) == normalizeName(expected) {
		return ext, true
	}
	return "", false
}

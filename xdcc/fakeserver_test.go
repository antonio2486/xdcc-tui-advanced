package xdcc

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBot describes an XDCC bot served by fakeServer.
type fakeBot struct {
	Name         string
	Data         []byte
	FileName     string // name announced in DCC SEND
	AnnounceSize int64  // size announced in DCC SEND (0 = len(Data))
	BytesPerSec  int    // 0 = unthrottled
	IgnoreResume bool   // never answer DCC RESUME
	StopAfter    int    // close the DCC connection after this many bytes (0 = never)
	NoAnswer     bool   // never answer XDCC SEND
}

// fakeServer is a minimal IRC server with XDCC bots, for integration tests.
// It speaks plain text only: TLS handshakes are closed, so the client falls
// back to plain text as it would on a real network without SSL.
type fakeServer struct {
	t    *testing.T
	ln   net.Listener
	bots map[string]*fakeBot

	mu          sync.Mutex
	resumes     []string              // DCC RESUME payloads received
	resumeAt    map[int]int64         // DCC port -> position accepted
	dccSessions int                   // DCC connections accepted
	acks        map[int][]int64       // DCC port -> acks received
	conns       map[net.Conn]struct{} // active IRC connections
	ircConns    int                   // total non-TLS IRC connections accepted
	connTimes   []time.Time           // accept timestamps for non-TLS IRC connections
	parted      []string              // channels parted
	quits       int                   // QUIT commands received

	// NickServ: registered accounts (nick -> password); if RegisteredOnly,
	// JOIN needs an identified connection (else 477).
	Accounts       map[string]string
	RegisteredOnly bool
	SilentNickServ bool          // never answer IDENTIFY
	NickServDelay  time.Duration // optional delay before NickServ replies
	WelcomeDelay   time.Duration // optional delay before 001 welcome
	MOTDLines      []string      // optional 372 MOTD lines sent after 001
	OnConnect      func()        // optional hook called when a non-TLS IRC conn is accepted
	OnWelcome      func()        // optional hook called right before 001 is sent
}

func newFakeServer(t *testing.T, bots ...*fakeBot) *fakeServer {
	return newFakeServerAt(t, "127.0.0.1", bots...)
}

func newFakeServerAt(t *testing.T, ip string, bots ...*fakeBot) *fakeServer {
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{
		t:        t,
		ln:       ln,
		bots:     map[string]*fakeBot{},
		resumeAt: map[int]int64{},
		acks:     map[int][]int64{},
		conns:    map[net.Conn]struct{}{},
	}
	for _, b := range bots {
		if b.FileName == "" {
			b.FileName = "test file.bin"
		}
		s.bots[strings.ToLower(b.Name)] = b
	}
	go s.serve()
	t.Cleanup(func() {
		ln.Close()
		s.DropAll()
	})
	return s
}

func (s *fakeServer) addr() string { return s.ln.Addr().String() }

func (s *fakeServer) hostPort() (string, int) {
	a := s.ln.Addr().(*net.TCPAddr)
	return a.IP.String(), a.Port
}

func (s *fakeServer) connCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ircConns
}

func (s *fakeServer) partedChannels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.parted...)
}

func (s *fakeServer) quitCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.quits
}

func (s *fakeServer) DropAll() {
	s.mu.Lock()
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.conns = map[net.Conn]struct{}{}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (s *fakeServer) url(bot string) IRCFile {
	return IRCFile{Network: s.addr(), Channel: "#test", UserName: bot, Slot: 1}
}

func (s *fakeServer) resumeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.resumes)
}

func (s *fakeServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *fakeServer) handle(c net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		c.Close()
	}()
	r := bufio.NewReader(c)
	if b, err := r.Peek(1); err != nil || b[0] == 0x16 { // TLS ClientHello
		return
	}
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.ircConns++
	s.connTimes = append(s.connTimes, time.Now())
	onConnect := s.OnConnect
	s.mu.Unlock()
	if onConnect != nil {
		onConnect()
	}

	var nick string
	identified := false
	joined := map[string]bool{}
	var wmu sync.Mutex
	send := func(line string) {
		wmu.Lock()
		defer wmu.Unlock()
		fmt.Fprintf(c, "%s\r\n", line)
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, arg, _ := strings.Cut(line, " ")
		switch cmd {
		case "NICK":
			nick = arg
		case "USER":
			if s.WelcomeDelay > 0 {
				time.Sleep(s.WelcomeDelay)
			}
			if s.OnWelcome != nil {
				s.OnWelcome()
			}
			send(fmt.Sprintf(":fake.server 001 %s :welcome", nick))
			for _, m := range s.MOTDLines {
				send(fmt.Sprintf(":fake.server 372 %s :%s", nick, m))
			}
		case "JOIN":
			if s.RegisteredOnly && !identified {
				send(fmt.Sprintf(":fake.server 477 %s %s :You need a registered nick to join that channel.", nick, arg))
				continue
			}
			ch := strings.ToLower(strings.TrimSpace(arg))
			if joined[ch] {
				// Real IRC servers do not re-echo JOIN when already in the channel.
				continue
			}
			joined[ch] = true
			send(fmt.Sprintf(":%s!u@h JOIN %s", nick, arg))
		case "PART":
			chField := strings.Fields(arg)
			if len(chField) > 0 {
				ch := chField[0]
				delete(joined, strings.ToLower(ch))
				s.mu.Lock()
				s.parted = append(s.parted, ch)
				s.mu.Unlock()
				send(fmt.Sprintf(":%s!u@h PART %s", nick, ch))
			}
		case "PING":
			send("PONG " + arg)
		case "QUIT":
			s.mu.Lock()
			s.quits++
			s.mu.Unlock()
			return
		case "PRIVMSG":
			target, text, _ := strings.Cut(arg, " :")
			if strings.EqualFold(target, "NickServ") {
				f := strings.Fields(text)
				if s.SilentNickServ || len(f) < 2 || !strings.EqualFold(f[0], "IDENTIFY") {
					continue
				}
				if s.NickServDelay > 0 {
					time.Sleep(s.NickServDelay)
				}
				acct, pw := nick, f[len(f)-1]
				if len(f) >= 3 {
					acct = f[1]
				}
				if want, ok := s.Accounts[acct]; ok && want == pw {
					identified = true
					send(fmt.Sprintf(":NickServ!s@services NOTICE %s :You are now identified for %s.", nick, acct))
				} else {
					send(fmt.Sprintf(":NickServ!s@services NOTICE %s :Invalid password for %s.", nick, acct))
				}
				continue
			}
			bot := s.bots[strings.ToLower(target)]
			if bot == nil {
				continue
			}
			switch {
			case strings.HasPrefix(strings.ToLower(text), "xdcc send"):
				if bot.NoAnswer {
					continue
				}
				port := s.startDCC(bot)
				size := bot.AnnounceSize
				if size == 0 {
					size = int64(len(bot.Data))
				}
				ip := binary.BigEndian.Uint32(net.ParseIP("127.0.0.1").To4())
				send(fmt.Sprintf(":%s!b@h PRIVMSG %s :\x01DCC SEND \"%s\" %d %d %d\x01", bot.Name, nick, bot.FileName, ip, port, size))
			case strings.HasPrefix(text, "\x01DCC RESUME "):
				payload := strings.Trim(text, "\x01")
				s.mu.Lock()
				s.resumes = append(s.resumes, payload)
				s.mu.Unlock()
				if bot.IgnoreResume {
					continue
				}
				f := strings.Fields(payload)
				port, _ := strconv.Atoi(f[len(f)-2])
				pos, _ := strconv.ParseInt(f[len(f)-1], 10, 64)
				s.mu.Lock()
				s.resumeAt[port] = pos
				s.mu.Unlock()
				send(fmt.Sprintf(":%s!b@h PRIVMSG %s :\x01DCC ACCEPT \"%s\" %d %d\x01", bot.Name, nick, bot.FileName, port, pos))
			}
		}
	}
}

// startDCC opens a one-shot DCC listener and returns its port.
func (s *fakeServer) startDCC(bot *fakeBot) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.t.Error(err)
		return 0
	}
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		defer ln.Close()
		ln.(*net.TCPListener).SetDeadline(time.Now().Add(20 * time.Second))
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		s.mu.Lock()
		s.dccSessions++
		pos := s.resumeAt[port]
		s.mu.Unlock()

		// Collect acks until the client closes. Closing with unread acks would
		// make TCP send a reset and discard data the client has not read yet.
		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			buf := make([]byte, 4)
			for {
				if _, err := ioReadFull(c, buf); err != nil {
					return
				}
				s.mu.Lock()
				s.acks[port] = append(s.acks[port], int64(binary.BigEndian.Uint32(buf)))
				s.mu.Unlock()
			}
		}()

		data := bot.Data[pos:]
		sent := 0
		const chunk = 16 * 1024
		for sent < len(data) {
			n := chunk
			if sent+n > len(data) {
				n = len(data) - sent
			}
			if bot.StopAfter > 0 && sent+n > bot.StopAfter {
				n = bot.StopAfter - sent
			}
			if n <= 0 {
				return
			}
			if _, err := c.Write(data[sent : sent+n]); err != nil {
				return
			}
			sent += n
			if bot.StopAfter > 0 && sent >= bot.StopAfter {
				// simulate the bot dropping the connection: give the client
				// time to read what was sent, then close
				time.Sleep(200 * time.Millisecond)
				return
			}
			if bot.BytesPerSec > 0 {
				time.Sleep(time.Duration(float64(n) / float64(bot.BytesPerSec) * float64(time.Second)))
			}
		}
		// wait for the client to close after the last ack
		select {
		case <-clientDone:
		case <-time.After(5 * time.Second):
		}
	}()
	return port
}

func ioReadFull(c net.Conn, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := c.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// TestRunFakeServer runs the fake server standalone for manual CLI tests:
//
//	XDCC_FAKE_SERVER=1 go test -run TestRunFakeServer -v ./xdcc/
//
// It serves SlowBot (throttled) and FastBot with the same 8 MiB file and
// prints the address. Skipped unless XDCC_FAKE_SERVER is set.
func TestRunFakeServer(t *testing.T) {
	if os.Getenv("XDCC_FAKE_SERVER") == "" {
		t.Skip("set XDCC_FAKE_SERVER=1 to run the standalone fake server")
	}
	data := payload(8 * 1024 * 1024)
	if out := os.Getenv("XDCC_FAKE_SERVER_DATA"); out != "" {
		os.WriteFile(out, data, 0o644)
	}
	srv := newFakeServer(t,
		&fakeBot{Name: "SlowBot", Data: data, BytesPerSec: 512 * 1024},
		&fakeBot{Name: "FastBot", Data: data, BytesPerSec: 4 * 1024 * 1024},
	)
	fmt.Printf("FAKE_SERVER_ADDR=%s\n", srv.addr())
	time.Sleep(10 * time.Minute)
}

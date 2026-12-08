package xdcc

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"xdcc-cli/servers"
)

// saslServer is a minimal IRC server for the SASL handshake.
type saslServer struct {
	ln      net.Listener
	support bool // ACK or NAK the sasl capability
	mu      sync.Mutex
	lines   []string
}

func newSASLServer(t *testing.T, support bool) *saslServer {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &saslServer{ln: ln, support: support}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *saslServer) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

func (s *saslServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	send := func(f string, a ...any) { fmt.Fprintf(c, f+"\r\n", a...) }
	nick, user, capping, welcomed := "", false, false, false
	welcome := func() {
		if nick != "" && user && !capping && !welcomed {
			welcomed = true
			send(":srv 001 %s :Welcome", nick)
		}
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		s.mu.Lock()
		s.lines = append(s.lines, line)
		s.mu.Unlock()
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "NICK":
			nick = f[1]
			welcome()
		case "USER":
			user = true
			welcome()
		case "CAP":
			if f[1] == "REQ" {
				capping = true
				if s.support {
					send(":srv CAP * ACK :sasl")
				} else {
					send(":srv CAP * NAK :sasl")
				}
			} else if f[1] == "END" {
				capping = false
				welcome()
			}
		case "AUTHENTICATE":
			if f[1] == "PLAIN" {
				send("AUTHENTICATE +")
				continue
			}
			raw, _ := base64.StdEncoding.DecodeString(f[1])
			if string(raw) == "me\x00me\x00pw" {
				send(":srv 900 %s me!u@h me :You are now logged in as me", nick)
				send(":srv 903 %s :SASL authentication successful", nick)
			} else {
				send(":srv 904 %s :SASL authentication failed", nick)
			}
		case "PRIVMSG":
			if strings.EqualFold(f[1], "NickServ") {
				send(":NickServ!s@srv NOTICE %s :Password accepted - you are now recognized.", nick)
			}
		}
	}
}

func waitState(t *testing.T, p *Pool, host, want string) SessionInfo {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s := p.Session(host); s != nil && s.Info().State == want {
			return s.Info()
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state of %s never became %q: %+v", host, want, p.Session(host).Info())
	return SessionInfo{}
}

func runSASL(t *testing.T, support bool) (*saslServer, *Pool) {
	srv := newSASLServer(t, support)
	port := srv.ln.Addr().(*net.TCPAddr).Port
	p := NewPool(PoolConfig{Stagger: time.Millisecond, ConnectTimeout: 5 * time.Second, IdentifyTimeout: 5 * time.Second})
	t.Cleanup(p.Close)
	p.Ensure(servers.Server{Host: "127.0.0.1", Port: port, TLS: "off", Nick: "me", Password: "pw", Autoconnect: true})
	waitState(t, p, "127.0.0.1", SessionIdentified)
	return srv, p
}

func TestSASLLogin(t *testing.T) {
	srv, p := runSASL(t, true)
	for _, l := range srv.got() {
		if strings.HasPrefix(l, "PRIVMSG NickServ") {
			t.Errorf("IDENTIFY sent although SASL succeeded: %q", l)
		}
	}
	for _, m := range p.Messages() {
		if strings.Contains(m.Text, "pw") || strings.Contains(m.Text, base64.StdEncoding.EncodeToString([]byte("me\x00me\x00pw"))) {
			t.Errorf("credentials in messages: %q", m.Text)
		}
	}
}

func TestSASLNotSupportedFallsBackToIdentify(t *testing.T) {
	srv, _ := runSASL(t, false)
	found := false
	for _, l := range srv.got() {
		if strings.HasPrefix(l, "PRIVMSG NickServ") {
			found = true
		}
	}
	if !found {
		t.Error("no NickServ IDENTIFY after the SASL NAK")
	}
}

package xdcc

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	irc "github.com/fluffle/goirc/client"
)

// SASL PLAIN login during registration (IRCv3). The server suspends the
// registration from "CAP REQ" until "CAP END", so the login happens before
// the user is visible, and networks exempt logged-in users from connection
// throttling. If the server does not support it, or the login fails, the
// session falls back to NickServ IDENTIFY after the welcome.

const (
	saslNone = iota
	saslPending
	saslDone
)

const saslTimeout = 15 * time.Second

func (s *Session) installSASL(on func(string, func(*irc.Conn, *irc.Line)), gen int) {
	end := func(c *irc.Conn, ok bool, why string) {
		s.mu.Lock()
		if s.sasl != saslPending {
			s.mu.Unlock()
			return
		}
		if ok {
			s.sasl = saslDone
		} else {
			s.sasl = saslNone
		}
		host := s.srv.Host
		s.mu.Unlock()
		if !ok {
			s.pool.addMsg(host, "SASL login failed ("+why+"), falling back to NickServ IDENTIFY")
		}
		c.Cap("END")
	}

	on(irc.REGISTER, func(c *irc.Conn, l *irc.Line) {
		s.mu.Lock()
		use := s.srv.Nick != "" && s.srv.Password != ""
		s.sasl = saslNone
		if use {
			s.sasl = saslPending
		}
		s.mu.Unlock()
		if !use {
			return
		}
		// "CAP REQ :sasl" was already sent by the transport (sessionDialer)
		time.AfterFunc(saslTimeout, func() {
			if s.current(gen) {
				end(c, false, "no answer")
			}
		})
	})
	on(irc.CAP, func(c *irc.Conn, l *irc.Line) {
		if len(l.Args) < 3 || !strings.Contains(" "+strings.ToLower(l.Args[2])+" ", " sasl ") {
			return
		}
		switch strings.ToUpper(l.Args[1]) {
		case "ACK":
			c.Raw("AUTHENTICATE PLAIN")
		case "NAK":
			end(c, false, "not supported by the server")
		}
	})
	on("AUTHENTICATE", func(c *irc.Conn, l *irc.Line) {
		if len(l.Args) == 0 || l.Args[0] != "+" {
			return
		}
		s.mu.Lock()
		nick, pass, pending := s.srv.Nick, s.srv.Password, s.sasl == saslPending
		s.mu.Unlock()
		if !pending {
			return
		}
		// the credentials go to the server only and are never recorded
		for _, chunk := range saslPlainChunks(nick, pass) {
			c.Raw("AUTHENTICATE " + chunk)
		}
	})
	on("903", func(c *irc.Conn, l *irc.Line) { end(c, true, "") })
	for _, code := range []string{"902", "904", "905", "906", "908"} {
		on(code, func(c *irc.Conn, l *irc.Line) { end(c, false, code+" "+l.Text()) })
	}
}

// saslPlainChunks encodes "nick\0nick\0password" in base64, split in
// 400-byte AUTHENTICATE payloads ("+" ends an exact multiple).
func saslPlainChunks(nick, pass string) []string {
	enc := base64.StdEncoding.EncodeToString([]byte(nick + "\x00" + nick + "\x00" + pass))
	var out []string
	for len(enc) >= 400 {
		out = append(out, enc[:400])
		enc = enc[400:]
	}
	if enc == "" {
		enc = "+"
	}
	return append(out, enc)
}

// StripFormatting removes mIRC formatting codes (bold, colours, italics,
// underline, reverse, reset) from text.
func StripFormatting(text string) string {
	if !strings.ContainsAny(text, "\x02\x03\x04\x0f\x11\x16\x1d\x1e\x1f") {
		return text
	}
	var b strings.Builder
	digits := func(i, max int, hex bool) int {
		n := 0
		for i < len(text) && n < max {
			ch := text[i]
			if (ch >= '0' && ch <= '9') || (hex && ((ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F'))) {
				i++
				n++
				continue
			}
			break
		}
		return i
	}
	for i := 0; i < len(text); {
		switch text[i] {
		case '\x03', '\x04':
			hex := text[i] == '\x04'
			max := 2
			if hex {
				max = 6
			}
			j := digits(i+1, max, hex)
			if j > i+1 && j+1 < len(text) && text[j] == ',' {
				if k := digits(j+1, max, hex); k > j+1 {
					j = k
				}
			}
			i = j
		case '\x02', '\x0f', '\x11', '\x16', '\x1d', '\x1e', '\x1f':
			i++
		default:
			b.WriteByte(text[i])
			i++
		}
	}
	return b.String()
}

// sessionDialer is the transport of pool sessions, registered as the proxy
// scheme "xdcc-session" because goirc has no other way to plug a dialer:
// it dials TCP, does the TLS handshake itself, and can put "CAP REQ :sasl"
// in front of the first line goirc writes (before NICK/USER).
type sessionDialer struct {
	forward  proxy.Dialer
	ssl      bool
	insecure bool
	sni      string
	sasl     bool
}

const dialScheme = "xdcc-session"

func init() {
	proxy.RegisterDialerType(dialScheme, func(u *url.URL, fwd proxy.Dialer) (proxy.Dialer, error) {
		q := u.Query()
		return &sessionDialer{forward: fwd, ssl: q.Get("tls") == "1", insecure: q.Get("insecure") == "1",
			sni: q.Get("sni"), sasl: q.Get("sasl") == "1"}, nil
	})
}

func sessionDialURL(host string, ssl, insecure, sasl bool) string {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	q := url.Values{"tls": {b(ssl)}, "insecure": {b(insecure)}, "sni": {host}, "sasl": {b(sasl)}}
	return dialScheme + "://session/?" + q.Encode()
}

func (d *sessionDialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

func (d *sessionDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var c net.Conn
	var err error
	if cd, ok := d.forward.(proxy.ContextDialer); ok {
		c, err = cd.DialContext(ctx, network, addr)
	} else {
		c, err = d.forward.Dial(network, addr)
	}
	if err != nil {
		return nil, err
	}
	if d.ssl {
		tc := tls.Client(c, &tls.Config{ServerName: d.sni, InsecureSkipVerify: d.insecure})
		hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := tc.HandshakeContext(hctx); err != nil {
			c.Close()
			return nil, err
		}
		c = tc
	}
	if d.sasl {
		c = &prefixConn{Conn: c, prefix: []byte("CAP REQ :sasl\r\n")}
	}
	return c, nil
}

// prefixConn writes prefix before the first write.
type prefixConn struct {
	net.Conn
	once   sync.Once
	prefix []byte
}

var errShortWrite = errors.New("short write")

func (p *prefixConn) Write(b []byte) (int, error) {
	var first []byte
	p.once.Do(func() { first = p.prefix })
	if first == nil {
		return p.Conn.Write(b)
	}
	n, err := p.Conn.Write(append(append([]byte(nil), first...), b...))
	n -= len(first)
	if n < 0 {
		n = 0
		if err == nil {
			err = errShortWrite
		}
	}
	return n, err
}

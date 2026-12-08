// Package servers keeps the list of IRC servers (networks) the tool knows:
// connection settings, optional registered nick, and how often searches
// listed them. See docs/DESIGN-servers.md (S-1..S-4).
package servers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"xdcc-cli/accounts"
)

// FormatVersion is the current file format.
const FormatVersion = 1

// DefaultPort is used when a network string has no port.
const DefaultPort = 6667

// Server is one network.
type Server struct {
	Host        string    `json:"host"` // identity, normalized (lower case, no port)
	Port        int       `json:"port"`
	TLS         string    `json:"tls"` // "auto" | "on" | "off"
	Nick        string    `json:"nick"`
	Password    string    `json:"password"`
	Autoconnect bool      `json:"autoconnect"`
	Uses        int       `json:"uses"`
	LastSeen    time.Time `json:"last_seen"`
}

// Account returns the registered nick to use, or nil for a random nick.
func (s *Server) Account() *accounts.Account {
	if s == nil || s.Nick == "" {
		return nil
	}
	return &accounts.Account{Nick: s.Nick, Password: s.Password}
}

// LoadOrMigrate loads path; if it does not exist yet, it imports
// accountsPath once (S-3) and saves the result. migrated reports the import.
func LoadOrMigrate(path, accountsPath string) (l *List, migrated bool, err error) {
	if _, err := os.Stat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		l, err := Load(path)
		return l, false, err
	}
	l, migrated, err = MigrateAccounts(accountsPath)
	if err != nil || !migrated {
		return l, false, err
	}
	return l, true, Save(path, l)
}

// Addr returns host:port.
func (s Server) Addr() string {
	return net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
}

// List is the content of servers.json.
type List struct {
	Version int      `json:"version"`
	Servers []Server `json:"servers"`
}

// DefaultPath returns $XDG_CONFIG_HOME/xdcc-cli/servers.json or
// ~/.config/xdcc-cli/servers.json.
func DefaultPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "servers.json"
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "xdcc-cli", "servers.json")
}

// Load reads the file. A missing file is an empty list. The file holds
// passwords, so it must not be readable by group or others.
func Load(path string) (*List, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return &List{Version: FormatVersion}, nil
	}
	if err != nil {
		return nil, err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s holds passwords and must be readable by you only: run 'chmod 600 %s'", path, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	l := &List{}
	if err := json.Unmarshal(data, l); err != nil {
		return nil, fmt.Errorf("invalid servers file %s: %v", path, err)
	}
	if l.Version == 0 {
		l.Version = FormatVersion
	}
	for i := range l.Servers {
		l.Servers[i].Host = Normalize(l.Servers[i].Host)
	}
	return l, nil
}

// Save writes the list atomically with mode 0600.
func Save(path string, l *List) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	l.Version = FormatVersion
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".servers-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Normalize returns the identity of a network: lower-case host, no port.
func Normalize(network string) string {
	host := strings.TrimSpace(network)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(host)
}

func splitPort(network string) (string, int) {
	if h, p, err := net.SplitHostPort(strings.TrimSpace(network)); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			return strings.ToLower(h), n
		}
		return strings.ToLower(h), DefaultPort
	}
	return Normalize(network), DefaultPort
}

func (l *List) index(host string) int {
	h := Normalize(host)
	for i := range l.Servers {
		if l.Servers[i].Host == h {
			return i
		}
	}
	return -1
}

// Get returns the server for host or host:port (case-insensitive), or nil.
func (l *List) Get(host string) *Server {
	if i := l.index(host); i >= 0 {
		return &l.Servers[i]
	}
	return nil
}

// Put inserts s, or replaces the entry with the same host.
func (l *List) Put(s Server) {
	s.Host = Normalize(s.Host)
	if i := l.index(s.Host); i >= 0 {
		l.Servers[i] = s
		return
	}
	l.Servers = append(l.Servers, s)
}

// Remove deletes the server with that host; it reports whether it existed.
func (l *List) Remove(host string) bool {
	i := l.index(host)
	if i < 0 {
		return false
	}
	l.Servers = append(l.Servers[:i], l.Servers[i+1:]...)
	return true
}

// MergeFromResults records the networks of a search (S-2): new hosts are
// added, known ones get uses+1 and last_seen. It returns how many were added.
func (l *List) MergeFromResults(networks []string, now time.Time) int {
	added := 0
	seen := map[string]bool{}
	for _, n := range networks {
		host, port := splitPort(n)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		if s := l.Get(host); s != nil {
			s.Uses++
			s.LastSeen = now
			continue
		}
		l.Servers = append(l.Servers, Server{Host: host, Port: port, TLS: "auto", Autoconnect: true, Uses: 1, LastSeen: now})
		added++
	}
	return added
}

// Sorted returns the servers by uses (descending), then host.
func (l *List) Sorted() []Server {
	out := append([]Server(nil), l.Servers...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Uses != out[j].Uses {
			return out[i].Uses > out[j].Uses
		}
		return out[i].Host < out[j].Host
	})
	return out
}

// MigrateAccounts imports an accounts.json ({host: {nick, password}}) into a
// new list (S-3). A missing file gives an empty list and false.
func MigrateAccounts(accountsPath string) (*List, bool, error) {
	l := &List{Version: FormatVersion}
	data, err := os.ReadFile(accountsPath)
	if errors.Is(err, os.ErrNotExist) {
		return l, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	raw := map[string]struct {
		Nick     string `json:"nick"`
		Password string `json:"password"`
	}{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, fmt.Errorf("invalid accounts file %s: %v", accountsPath, err)
	}
	hosts := make([]string, 0, len(raw))
	for h := range raw {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		a := raw[h]
		host, port := splitPort(h)
		l.Put(Server{Host: host, Port: port, TLS: "auto", Nick: a.Nick, Password: a.Password, Autoconnect: true})
	}
	return l, true, nil
}

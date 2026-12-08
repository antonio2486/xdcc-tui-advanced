// Package accounts loads registered IRC nicks (NickServ accounts) per network.
//
// File: $XDG_CONFIG_HOME/xdcc-cli/accounts.json (default
// ~/.config/xdcc-cli/accounts.json), readable by the owner only (0600):
//
//	{
//	  "irc.example.net": {"nick": "mynick", "password": "secret"}
//	}
//
// Keys are network host names, without port, case-insensitive.
package accounts

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// Account is a registered nick on one network.
type Account struct {
	Nick     string `json:"nick"`
	Password string `json:"password"`
}

// String never shows the password.
func (a Account) String() string { return a.Nick }

// Set maps network hosts (lower case) to accounts.
type Set map[string]Account

// DefaultPath returns the default accounts file.
func DefaultPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "accounts.json"
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "xdcc-cli", "accounts.json")
}

// Load reads the accounts file. A missing file is an empty Set, not an error.
// A file readable by group or others is refused, since it holds passwords.
func Load(path string) (Set, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Set{}, nil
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
	raw := map[string]Account{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid accounts file %s: %v", path, err)
	}
	set := Set{}
	for host, a := range raw {
		if a.Nick == "" || a.Password == "" {
			return nil, fmt.Errorf("invalid accounts file %s: %q needs both nick and password", path, host)
		}
		set[normalizeHost(host)] = a
	}
	return set, nil
}

// For returns the account for a network ("host" or "host:port"), if any.
func (s Set) For(network string) *Account {
	if a, ok := s[normalizeHost(network)]; ok {
		return &a
	}
	return nil
}

func normalizeHost(network string) string {
	host := network
	if h, _, err := net.SplitHostPort(network); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSpace(host))
}

// Package config holds the user settings that are not about servers:
// $XDG_CONFIG_HOME/xdcc-cli/config.json (default ~/.config/xdcc-cli/config.json).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Config is the content of config.json.
type Config struct {
	DownloadDir string `json:"download_dir,omitempty"`
}

// DefaultPath returns the config file path.
func DefaultPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "config.json"
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "xdcc-cli", "config.json")
}

// Load reads the config; a missing file is an empty config.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("invalid config file %s: %v", path, err)
	}
	return c, nil
}

// Save writes the config atomically.
func Save(path string, c *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SystemDownloadDir is $XDG_DOWNLOAD_DIR, or ~/Downloads.
func SystemDownloadDir() string {
	if d := os.Getenv("XDG_DOWNLOAD_DIR"); d != "" {
		return ExpandHome(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, "Downloads")
}

// DownloadDir returns the configured download directory, or the system one.
func (c *Config) DownloadDirOrDefault() string {
	if c != nil && c.DownloadDir != "" {
		return ExpandHome(c.DownloadDir)
	}
	return SystemDownloadDir()
}

// ExpandHome turns a leading "~" into the home directory.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// FreeSpace returns the bytes available to the user on the filesystem of dir.
func FreeSpace(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// IsDir reports whether p is an existing directory.
func IsDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// CompleteDir completes a directory path for tab completion: the longest
// common prefix of the matching sub-directories, with a trailing "/" when
// there is exactly one. It also returns the candidates.
func CompleteDir(input string) (string, []string) {
	expanded := ExpandHome(input)
	dir, prefix := filepath.Split(expanded)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return input, nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 && !IsDir(filepath.Join(dir, e.Name())) {
			continue
		}
		if strings.HasPrefix(e.Name(), prefix) && (prefix != "" || !strings.HasPrefix(e.Name(), ".")) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return input, nil
	}
	common := names[0]
	for _, n := range names[1:] {
		for !strings.HasPrefix(n, common) {
			common = common[:len(common)-1]
		}
	}
	// keep the user's own spelling of the directory part (e.g. "~/")
	head := input[:len(input)-len(prefix)]
	out := head + common
	if len(names) == 1 {
		out += string(filepath.Separator)
	}
	return out, names
}

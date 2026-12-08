// Package history records the completed downloads:
// $XDG_STATE_HOME/xdcc-cli/history.json (default ~/.local/state/xdcc-cli).
package history

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Entry is one completed download.
type Entry struct {
	Name        string        `json:"name"`
	Size        int64         `json:"size"`
	Dir         string        `json:"dir"`
	CompletedAt time.Time     `json:"completed_at"`
	Duration    time.Duration `json:"duration"` // time spent receiving, over all sessions
	AvgBps      float64       `json:"avg_bps"`  // bytes received / Duration
	Network     string        `json:"network"`
	Channel     string        `json:"channel,omitempty"`
	Bot         string        `json:"bot"`
}

// DefaultPath returns the history file path.
func DefaultPath() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "history.json"
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "xdcc-cli", "history.json")
}

// Load reads the history, oldest first; a missing file is empty.
func Load(path string) ([]Entry, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Entry
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// Append adds e to the file at path (atomic rewrite).
func Append(path string, e Entry) error {
	list, err := Load(path)
	if err != nil {
		return err
	}
	list = append(list, e)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

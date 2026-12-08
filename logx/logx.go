// Package logx writes messages both to the screen and to a log file.
//
// Screen lines carry the time; file lines also carry the date. When stdout is
// a terminal, a status line (download progress) is kept at the bottom and
// redrawn below the messages.
package logx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"xdcc-cli/ui/theme"
)

var (
	mu       sync.Mutex
	file     io.WriteCloser
	filePath string
	isTTY    bool
	status   = map[string]string{}
	drawn    bool
	quiet    bool
	sink     func(tag, line string)
)

// SetSink sends every Printf line (formatted, without the time) to fn. fn is
// called outside the logx lock, so it may call logx. nil removes it.
func SetSink(fn func(tag, line string)) {
	mu.Lock()
	sink = fn
	mu.Unlock()
}

// SetQuiet disables screen output (the log file is still written). Used by tests.
func SetQuiet(q bool) {
	mu.Lock()
	quiet = q
	mu.Unlock()
}

func init() {
	if fi, err := os.Stdout.Stat(); err == nil {
		isTTY = fi.Mode()&os.ModeCharDevice != 0
	}
}

// DefaultPath returns the default log file path:
// $XDG_STATE_HOME/xdcc-cli/xdcc.log or ~/.local/state/xdcc-cli/xdcc.log
func DefaultPath() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "xdcc.log"
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "xdcc-cli", "xdcc.log")
}

// Open opens the log file in append mode. An empty path disables file logging.
func Open(path string) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	mu.Lock()
	file, filePath = f, path
	mu.Unlock()
	return nil
}

// Path returns the log file in use ("" if disabled).
func Path() string {
	mu.Lock()
	defer mu.Unlock()
	return filePath
}

// Close closes the log file and clears the status line.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	clearStatusLocked()
	if file != nil {
		file.Close()
		file = nil
	}
}

// Printf writes a message. tag identifies the source (e.g. a download) and may be empty.
func Printf(tag, format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	now := time.Now()
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")

	mu.Lock()
	prefix := ""
	if tag != "" {
		prefix = "[" + tag + "] "
	}
	for _, line := range lines {
		if file != nil {
			fmt.Fprintf(file, "%s %s%s\n", now.Format("2006-01-02 15:04:05"), prefix, line)
		}
		if quiet {
			continue
		}
		clearStatusLocked()
		fmt.Fprintf(os.Stdout, "%s %s%s\n", now.Format("15:04:05"), prefix, theme.HighlightLog(line))
	}
	drawStatusLocked()
	fn := sink
	mu.Unlock()

	if fn != nil {
		for _, line := range lines {
			fn(tag, line)
		}
	}
}

// SetStatus sets the status line of a source (screen only, not written to the file).
func SetStatus(tag, text string) {
	mu.Lock()
	defer mu.Unlock()
	if text == "" {
		delete(status, tag)
	} else {
		status[tag] = text
	}
	clearStatusLocked()
	drawStatusLocked()
}

func clearStatusLocked() {
	if isTTY && drawn {
		fmt.Fprint(os.Stdout, "\r\033[K")
		drawn = false
	}
}

func drawStatusLocked() {
	if quiet || !isTTY || len(status) == 0 {
		return
	}
	keys := make([]string, 0, len(status))
	for k := range status {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, status[k])
	}
	line := []rune("» " + strings.Join(parts, " | "))
	width := 100
	if c, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && c > 10 {
		width = c
	}
	if len(line) > width-1 {
		line = append(line[:width-2], '…')
	}
	fmt.Fprint(os.Stdout, string(line))
	drawn = true
}

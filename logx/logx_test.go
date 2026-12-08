package logx

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSetSinkReceivesFormattedLinesWithoutTimestamp(t *testing.T) {
	SetQuiet(true)
	defer SetQuiet(false)
	defer SetSink(nil)

	type entry struct {
		tag  string
		line string
	}
	var mu sync.Mutex
	var got []entry

	SetSink(func(tag, line string) {
		mu.Lock()
		got = append(got, entry{tag: tag, line: line})
		mu.Unlock()
	})

	Printf("01:1", "connected to %s:%d", "irc.example.org", 6697)
	Printf("", "plain message")
	Printf("dl", "first line\nsecond line\n")

	mu.Lock()
	defer mu.Unlock()

	want := []entry{
		{tag: "01:1", line: "connected to irc.example.org:6697"},
		{tag: "", line: "plain message"},
		{tag: "dl", line: "first line"},
		{tag: "dl", line: "second line"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d sink calls (%+v), want %d (%+v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestSetSinkNilRemovesSink(t *testing.T) {
	SetQuiet(true)
	defer SetQuiet(false)
	defer SetSink(nil)

	called := 0
	SetSink(func(tag, line string) {
		called++
	})
	Printf("tag", "before removal")
	if called != 1 {
		t.Fatalf("expected 1 call before SetSink(nil), got %d", called)
	}

	SetSink(nil)
	Printf("tag", "after removal")
	if called != 1 {
		t.Fatalf("expected no calls after SetSink(nil), got %d", called)
	}
}

func TestSetSinkCalledOutsideLock(t *testing.T) {
	SetQuiet(true)
	defer SetQuiet(false)
	defer SetSink(nil)

	done := make(chan struct{})
	SetSink(func(tag, line string) {
		// Path() acquires logx's internal mutex; if the sink were invoked
		// while the lock is held, this would deadlock.
		_ = Path()
		close(done)
	})

	go Printf("tag", "trigger sink")

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sink deadlocked when calling logx.Path() (sink must be called outside the lock)")
	}
}

func TestLogFileHasNoANSIForStatusKeywords(t *testing.T) {
	SetQuiet(true)
	defer SetQuiet(false)
	defer SetSink(nil)

	logPath := filepath.Join(t.TempDir(), "xdcc.log")
	if err := Open(logPath); err != nil {
		t.Fatalf("Open(%q): %v", logPath, err)
	}
	defer Close()

	messages := []string{
		"ERROR: connection refused",
		"WARNING: size mismatch",
		"COMPLETED: debian.iso",
		"INTERRUPTED: user cancelled",
		"STOPPED: time limit reached",
		"ALREADY DOWNLOADED: debian.iso",
	}
	for _, msg := range messages {
		Printf("01:1", "%s", msg)
	}
	Close()

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", logPath, err)
	}
	content := string(data)

	if strings.Contains(content, "\x1b[") {
		t.Errorf("log file contains ANSI escape codes:\n%q", content)
	}
	for _, msg := range messages {
		if !strings.Contains(content, msg) {
			t.Errorf("log file missing expected message %q", msg)
		}
	}
}

func TestSetQuietSuppressesScreenOutput(t *testing.T) {
	defer SetQuiet(false)
	defer SetSink(nil)

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = origStdout
	}()

	logPath := filepath.Join(t.TempDir(), "quiet.log")
	if err := Open(logPath); err != nil {
		t.Fatalf("Open(%q): %v", logPath, err)
	}
	defer Close()

	var sinkLines []string
	SetSink(func(tag, line string) {
		sinkLines = append(sinkLines, line)
	})

	SetQuiet(true)
	Printf("quiet-test", "ERROR: should not appear on stdout")
	Close()

	w.Close()
	os.Stdout = origStdout

	var stdoutBuf bytes.Buffer
	if _, err := io.Copy(&stdoutBuf, r); err != nil {
		t.Fatalf("reading stdout pipe: %v", err)
	}
	r.Close()

	if stdoutBuf.Len() != 0 {
		t.Errorf("expected no stdout output when quiet=true, got %q", stdoutBuf.String())
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", logPath, err)
	}
	if !strings.Contains(string(data), "ERROR: should not appear on stdout") {
		t.Errorf("expected message in log file when quiet=true, got %q", string(data))
	}
	if len(sinkLines) != 1 || sinkLines[0] != "ERROR: should not appear on stdout" {
		t.Errorf("expected sink to still receive message when quiet=true, got %v", sinkLines)
	}
}

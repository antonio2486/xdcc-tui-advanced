package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"xdcc-cli/history"
	"xdcc-cli/search"
	"xdcc-cli/xdcc"
)

func newHistoryModel(t *testing.T, starter *fakeStarter) (Model, string, string) {
	t.Helper()
	withColorProfile(t, termenv.Ascii)
	out := t.TempDir()
	hp := filepath.Join(t.TempDir(), "history.json")
	res := sampleSearchResult(t)
	m := New(Config{OutDir: out, HistoryPath: hp, Start: starter.Start,
		Search: func([]string) (*search.Result, error) { return res, nil }})
	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)
	return m, out, hp
}

func TestCompletedDownloadMovesToHistory(t *testing.T) {
	starter := &fakeStarter{}
	m, _, hp := newHistoryModel(t, starter)
	m, cmd := sendKey(m, keyRunes("d"))
	m, wait := runStartCmd(t, m, cmd)
	tr := starter.transfer(0)
	m, wait = deliverEvent(t, m, wait, tr, &xdcc.TransferStartedEvent{FileSize: 1000})
	m, wait = deliverEvent(t, m, wait, tr, &xdcc.TransferProgessEvent{Position: 1000, FileSize: 1000})
	m, _ = deliverEvent(t, m, wait, tr, &xdcc.TransferCompletedEvent{})

	name := m.Downloads()[0].Name
	if !strings.Contains(m.View(), "No downloads in progress") {
		t.Errorf("completed download still in the downloads list:\n%s", m.View())
	}
	h := m.History()
	if len(h) != 1 || h[0].Name != name || h[0].Size != 1000 || h[0].Bot == "" || h[0].Network == "" {
		t.Fatalf("history = %+v", h)
	}
	saved, err := history.Load(hp)
	if err != nil || len(saved) != 1 {
		t.Fatalf("history file: %+v %v", saved, err)
	}
	m, _ = sendKey(m, keyRunes("h"))
	if m.Screen() != "history" || !strings.Contains(m.View(), name) {
		t.Fatalf("history screen %q:\n%s", m.Screen(), m.View())
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.Screen() != "downloads" {
		t.Errorf("esc from history: %q", m.Screen())
	}
	// a new model loads the saved history
	if m2 := New(Config{HistoryPath: hp, Search: func([]string) (*search.Result, error) { return nil, nil }}); len(m2.History()) != 1 {
		t.Errorf("history not loaded at start: %+v", m2.History())
	}
}

func TestDeleteInterruptedDownload(t *testing.T) {
	starter := &fakeStarter{}
	m, out, _ := newHistoryModel(t, starter)
	m, cmd := sendKey(m, keyRunes("d"))
	m, wait := runStartCmd(t, m, cmd)
	name := m.Downloads()[0].Name
	p := &xdcc.PartFile{Dir: out, Name: xdcc.SafeFileName(name)}
	os.WriteFile(p.PartPath(), []byte("partial"), 0o644)
	os.WriteFile(p.MetaPath(), []byte("{}"), 0o644)
	m, _ = deliverEvent(t, m, wait, starter.transfer(0), &xdcc.TransferInterruptedEvent{})

	m = ensureScreen(m, "downloads")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyDelete})
	if m.Screen() != "confirm-delete-download" {
		t.Fatalf("after delete: %q", m.Screen())
	}
	m, _ = sendKey(m, keyRunes("n"))
	if _, err := os.Stat(p.PartPath()); err != nil || len(m.Downloads()) != 1 {
		t.Fatal("'n' must keep the file and the row")
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyDelete})
	m, _ = sendKey(m, keyRunes("y"))
	for _, f := range []string{p.PartPath(), p.MetaPath()} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s still on disk", f)
		}
	}
	if len(m.Downloads()) != 0 {
		t.Errorf("row not removed: %+v", m.Downloads())
	}
}

func TestShiftTabCyclesBackwards(t *testing.T) {
	withColorProfile(t, termenv.Ascii)
	m := New(Config{Pool: newFakePool(), Search: func([]string) (*search.Result, error) { return &search.Result{}, nil }})
	for _, want := range []string{"servers", "downloads", "search"} {
		m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyShiftTab})
		if m.Screen() != want {
			t.Fatalf("shift+tab: %q, want %q", m.Screen(), want)
		}
	}
	m = New(Config{Search: func([]string) (*search.Result, error) { return &search.Result{}, nil }})
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.Screen() != "servers" {
		t.Fatalf("shift+tab without pool: %q, want servers", m.Screen())
	}
}

package ui

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"xdcc-cli/search"
	"xdcc-cli/xdcc"
)

type fakeTransfer struct {
	events chan xdcc.TransferEvent
}

func newFakeTransfer() *fakeTransfer {
	return &fakeTransfer{events: make(chan xdcc.TransferEvent, 32)}
}

func (f *fakeTransfer) Start() error                        { return nil }
func (f *fakeTransfer) PollEvents() chan xdcc.TransferEvent { return f.events }

type fakeStarter struct {
	mu        sync.Mutex
	calls     []xdcc.Config
	transfers []*fakeTransfer
	nextErr   error
}

func (s *fakeStarter) Start(cfg xdcc.Config) (xdcc.Transfer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, cfg)
	if s.nextErr != nil {
		err := s.nextErr
		s.nextErr = nil
		return nil, err
	}
	tr := newFakeTransfer()
	s.transfers = append(s.transfers, tr)
	return tr, nil
}

func (s *fakeStarter) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *fakeStarter) call(i int) xdcc.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[i]
}

func (s *fakeStarter) transfer(i int) *fakeTransfer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transfers[i]
}

// execCmdWithTimeout runs a single tea.Cmd with a timeout so a blocking
// PollEvents read cannot hang the test suite.
func execCmdWithTimeout(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() {
		ch <- cmd()
	}()
	var msg tea.Msg
	select {
	case msg = <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("tea.Cmd timed out (unexpectedly blocked)")
	}
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, execCmdWithTimeout(t, c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

// runStartCmd executes the command returned when initiating a download, feeds
// the resulting start/error message into m, and returns the updated model plus
// the chained wait-event command (without executing the blocking read yet).
func runStartCmd(t *testing.T, m Model, cmd tea.Cmd) (Model, tea.Cmd) {
	t.Helper()
	var nextCmd tea.Cmd
	for _, msg := range execCmdWithTimeout(t, cmd) {
		if !isAppMsg(msg) {
			continue
		}
		var next tea.Model
		next, nextCmd = m.Update(msg)
		m = next.(Model)
	}
	return m, nextCmd
}

// deliverEvent pushes ev into tr.events, runs waitCmd to receive the resulting
// TransferMsg, feeds it to m, and returns the updated model and next waitCmd.
func deliverEvent(t *testing.T, m Model, waitCmd tea.Cmd, tr *fakeTransfer, ev xdcc.TransferEvent) (Model, tea.Cmd) {
	t.Helper()
	tr.events <- ev
	var nextCmd tea.Cmd
	for _, msg := range execCmdWithTimeout(t, waitCmd) {
		if !isAppMsg(msg) {
			continue
		}
		var next tea.Model
		next, nextCmd = m.Update(msg)
		m = next.(Model)
	}
	return m, nextCmd
}

func newModelWithResults(t *testing.T, starter *fakeStarter) Model {
	t.Helper()
	withColorProfile(t, termenv.Ascii)
	fakeRes := sampleSearchResult(t)
	m := New(Config{
		OutDir: t.TempDir(),
		Search: func(keywords []string) (*search.Result, error) {
			return fakeRes, nil
		},
		Start: starter.Start,
	})
	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	return runAppCmds(m, cmd)
}

func ensureScreen(m Model, want string) Model {
	// The tab cycle has three tabs (search, downloads, servers).
	for i := 0; i < 3 && m.Screen() != want; i++ {
		m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	}
	return m
}

func TestDownloadStartFromResultsAndSources(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	// Press 'd' on first result -> starts source 1 (IsoBotA).
	m, cmd := sendKey(m, keyRunes("d"))
	m, _ = runStartCmd(t, m, cmd)

	if starter.callCount() != 1 {
		t.Fatalf("Starter calls = %d, want 1", starter.callCount())
	}
	if got := starter.call(0).File.UserName; got != "IsoBotA" {
		t.Errorf("source 1 bot = %q, want %q", got, "IsoBotA")
	}

	dls := m.Downloads()
	if len(dls) != 1 {
		t.Fatalf("len(Downloads()) = %d, want 1", len(dls))
	}
	if dls[0].State != "connecting" {
		t.Errorf("State = %q, want %q", dls[0].State, "connecting")
	}
	if dls[0].Name != "debian-12.5.0-amd64-netinst.iso" {
		t.Errorf("Name = %q, want %q", dls[0].Name, "debian-12.5.0-amd64-netinst.iso")
	}
	if !strings.Contains(dls[0].Source, "IsoBotA") {
		t.Errorf("Source = %q, want to contain %q", dls[0].Source, "IsoBotA")
	}

	// Return to search if 'd' switched to downloads, move to second result,
	// open sources with Enter, and start with Enter.
	m = ensureScreen(m, "search")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.Screen() != "sources" {
		t.Fatalf("Screen() = %q, want %q", m.Screen(), "sources")
	}
	m, cmd = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = runStartCmd(t, m, cmd)

	if starter.callCount() != 2 {
		t.Fatalf("Starter calls = %d, want 2", starter.callCount())
	}
	if got := starter.call(1).File.UserName; got != "UbuntuBot" {
		t.Errorf("second download bot = %q, want %q", got, "UbuntuBot")
	}
	if len(m.Downloads()) != 2 {
		t.Fatalf("len(Downloads()) = %d, want 2", len(m.Downloads()))
	}
}

func TestDownloadStateTransitions(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	// Start first download.
	m, cmd := sendKey(m, keyRunes("d"))
	m, waitCmd := runStartCmd(t, m, cmd)
	tr := starter.transfer(0)

	m, waitCmd = deliverEvent(t, m, waitCmd, tr, &xdcc.TransferStateEvent{State: "waiting"})
	if got := m.Downloads()[0].State; got != "waiting" {
		t.Errorf("after waiting event: State = %q, want %q", got, "waiting")
	}

	m, waitCmd = deliverEvent(t, m, waitCmd, tr, &xdcc.TransferStateEvent{State: "resuming"})
	if got := m.Downloads()[0].State; got != "resuming" {
		t.Errorf("after resuming event: State = %q, want %q", got, "resuming")
	}

	m, waitCmd = deliverEvent(t, m, waitCmd, tr, &xdcc.TransferStartedEvent{FileSize: 1000})
	if got := m.Downloads()[0].State; got != "receiving" {
		t.Errorf("after started event: State = %q, want %q", got, "receiving")
	}

	m, waitCmd = deliverEvent(t, m, waitCmd, tr, &xdcc.TransferProgessEvent{Position: 400, FileSize: 1000})
	dl := m.Downloads()[0]
	if dl.State != "receiving" || dl.Position != 400 || dl.Size != 1000 {
		t.Errorf("after progress event: got %+v, want receiving 400/1000", dl)
	}

	m, _ = deliverEvent(t, m, waitCmd, tr, &xdcc.TransferCompletedEvent{})
	if got := m.Downloads()[0].State; got != "completed" {
		t.Errorf("after completed event: State = %q, want %q", got, "completed")
	}

	// AlreadyDone -> "already downloaded".
	m = ensureScreen(m, "search")
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd = sendKey(m, keyRunes("d"))
	m, waitCmd = runStartCmd(t, m, cmd)
	m, _ = deliverEvent(t, m, waitCmd, starter.transfer(1), &xdcc.TransferCompletedEvent{AlreadyDone: true})
	if got := m.Downloads()[1].State; got != "already downloaded" {
		t.Errorf("after AlreadyDone: State = %q, want %q", got, "already downloaded")
	}

	// Aborted -> "failed" with error visible in View().
	m2 := newModelWithResults(t, &fakeStarter{})
	s2 := &fakeStarter{}
	m2 = newModelWithResults(t, s2)
	m2, cmd = sendKey(m2, keyRunes("d"))
	m2, waitCmd = runStartCmd(t, m2, cmd)
	m2, _ = deliverEvent(t, m2, waitCmd, s2.transfer(0), &xdcc.TransferAbortedEvent{Error: "dcc refused"})
	if got := m2.Downloads()[0].State; got != "failed" {
		t.Errorf("after Aborted: State = %q, want %q", got, "failed")
	}
	m2 = ensureScreen(m2, "downloads")
	if !strings.Contains(m2.View(), "dcc refused") {
		t.Errorf("downloads View() missing abort error %q:\n%s", "dcc refused", m2.View())
	}

	// Interrupted -> "interrupted".
	s3 := &fakeStarter{}
	m3 := newModelWithResults(t, s3)
	m3, cmd = sendKey(m3, keyRunes("d"))
	m3, waitCmd = runStartCmd(t, m3, cmd)
	m3, _ = deliverEvent(t, m3, waitCmd, s3.transfer(0), &xdcc.TransferInterruptedEvent{})
	if got := m3.Downloads()[0].State; got != "interrupted" {
		t.Errorf("after Interrupted: State = %q, want %q", got, "interrupted")
	}
}

func TestDownloadStarterErrors(t *testing.T) {
	// Generic Starter error -> "failed" with error in View().
	s1 := &fakeStarter{nextErr: errors.New("disk full")}
	m1 := newModelWithResults(t, s1)
	m1, cmd := sendKey(m1, keyRunes("d"))
	m1, _ = runStartCmd(t, m1, cmd)

	if len(m1.Downloads()) != 1 || m1.Downloads()[0].State != "failed" {
		t.Fatalf("Downloads() = %+v, want 1 failed row", m1.Downloads())
	}
	m1 = ensureScreen(m1, "downloads")
	if !strings.Contains(m1.View(), "disk full") {
		t.Errorf("View() missing starter error %q:\n%s", "disk full", m1.View())
	}

	// *xdcc.ErrLocked -> "failed".
	s2 := &fakeStarter{nextErr: &xdcc.ErrLocked{PID: "12345"}}
	m2 := newModelWithResults(t, s2)
	m2, cmd = sendKey(m2, keyRunes("d"))
	m2, _ = runStartCmd(t, m2, cmd)

	if len(m2.Downloads()) != 1 || m2.Downloads()[0].State != "failed" {
		t.Fatalf("Downloads() on ErrLocked = %+v, want 1 failed row", m2.Downloads())
	}
}

func TestDownloadDuplicateActiveRefused(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	m, cmd := sendKey(m, keyRunes("d"))
	m, _ = runStartCmd(t, m, cmd)
	if starter.callCount() != 1 {
		t.Fatalf("Starter calls = %d, want 1", starter.callCount())
	}

	// Pressing 'd' again on the same active file must be refused.
	m = ensureScreen(m, "search")
	m, cmd = sendKey(m, keyRunes("d"))
	if cmd != nil {
		m, _ = runStartCmd(t, m, cmd)
	}
	if starter.callCount() != 1 {
		t.Errorf("duplicate active download was not refused: Starter calls = %d, want 1", starter.callCount())
	}
	if len(m.Downloads()) != 1 {
		t.Errorf("len(Downloads()) = %d, want 1", len(m.Downloads()))
	}
}

func TestDownloadInterruptWithX(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	m, cmd := sendKey(m, keyRunes("d"))
	m, waitCmd := runStartCmd(t, m, cmd)

	// Switch to downloads and press 'x'.
	m = ensureScreen(m, "downloads")
	m, _ = sendKey(m, keyRunes("x"))

	if starter.call(0).Ctx == nil || starter.call(0).Ctx.Err() == nil {
		t.Fatal("pressing 'x' did not cancel Starter Ctx")
	}

	m, _ = deliverEvent(t, m, waitCmd, starter.transfer(0), &xdcc.TransferInterruptedEvent{})
	if got := m.Downloads()[0].State; got != "interrupted" {
		t.Errorf("State = %q, want %q", got, "interrupted")
	}
}

func TestDownloadSwitchSourceWithS(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	// Start source 1 (IsoBotA) of result 1 (which has IsoBotA and IsoBotB).
	m, cmd := sendKey(m, keyRunes("d"))
	m, waitCmd := runStartCmd(t, m, cmd)

	// Switch to downloads and press 's'.
	m = ensureScreen(m, "downloads")
	m, _ = sendKey(m, keyRunes("s"))

	if starter.call(0).Ctx == nil || starter.call(0).Ctx.Err() == nil {
		t.Fatal("pressing 's' on active row did not cancel Starter Ctx")
	}

	// After terminal event arrives, Screen() should open "sources" for that file.
	m, _ = deliverEvent(t, m, waitCmd, starter.transfer(0), &xdcc.TransferInterruptedEvent{})
	if got := m.Screen(); got != "sources" {
		t.Fatalf("Screen() after switch terminal event = %q, want %q", got, "sources")
	}

	// Pick source 2 (IsoBotB) and start it.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = runStartCmd(t, m, cmd)

	if starter.callCount() != 2 {
		t.Fatalf("Starter calls = %d, want 2", starter.callCount())
	}
	if starter.call(1).ExpectedName != starter.call(0).ExpectedName {
		t.Errorf("ExpectedName changed: got %q, want %q", starter.call(1).ExpectedName, starter.call(0).ExpectedName)
	}
	if got := starter.call(1).File.UserName; got != "IsoBotB" {
		t.Errorf("switched bot = %q, want %q", got, "IsoBotB")
	}
	if len(m.Downloads()) != 1 {
		t.Errorf("len(Downloads()) = %d, want 1 (switching should reuse the row)", len(m.Downloads()))
	}
}

func TestDownloadRetryWithR(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	m, cmd := sendKey(m, keyRunes("d"))
	m, waitCmd := runStartCmd(t, m, cmd)
	m, _ = deliverEvent(t, m, waitCmd, starter.transfer(0), &xdcc.TransferAbortedEvent{Error: "timeout"})

	// Switch to downloads and press 'r' to retry the failed row.
	m = ensureScreen(m, "downloads")
	m, cmd = sendKey(m, keyRunes("r"))
	m, _ = runStartCmd(t, m, cmd)

	if starter.callCount() != 2 {
		t.Fatalf("Starter calls after retry = %d, want 2", starter.callCount())
	}
	if starter.call(1).File != starter.call(0).File {
		t.Errorf("retry File = %+v, want %+v", starter.call(1).File, starter.call(0).File)
	}
}

func TestDownloadQuitConfirmation(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	m, cmd := sendKey(m, keyRunes("d"))
	m, waitCmd := runStartCmd(t, m, cmd)

	// Press 'q' with active download -> confirm-quit, no tea.QuitMsg.
	m, cmd = sendKey(m, keyRunes("q"))
	if got := m.Screen(); got != "confirm-quit" {
		t.Fatalf("Screen() = %q, want %q", got, "confirm-quit")
	}
	if hasQuitMsg(cmd) {
		t.Fatal("'q' with active download must not quit immediately")
	}

	// Press 'n' -> back, download still active.
	m, _ = sendKey(m, keyRunes("n"))
	if m.Screen() == "confirm-quit" {
		t.Fatal("pressing 'n' did not leave confirm-quit")
	}
	if starter.call(0).Ctx.Err() != nil {
		t.Fatal("pressing 'n' should not cancel active download")
	}

	// Press 'q' then 'y' -> cancels active Ctx and returns a timeout cmd.
	m, _ = sendKey(m, keyRunes("q"))
	m, yCmd := sendKey(m, keyRunes("y"))
	if starter.call(0).Ctx.Err() == nil {
		t.Fatal("pressing 'y' did not cancel active download Ctx")
	}
	if yCmd == nil {
		t.Error("expected a timeout tea.Cmd when confirming quit with active downloads")
	}

	// Once the terminal event arrives, Update returns tea.QuitMsg.
	m, quitCmd := deliverEvent(t, m, waitCmd, starter.transfer(0), &xdcc.TransferInterruptedEvent{})
	if !hasQuitMsg(quitCmd) {
		t.Fatal("expected tea.QuitMsg once all active downloads finish after 'y'")
	}
}

func TestTabCyclesWithoutPool(t *testing.T) {
	starter := &fakeStarter{}
	m := newModelWithResults(t, starter)

	if m.Screen() != "search" {
		t.Fatalf("initial Screen() = %q, want %q", m.Screen(), "search")
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.Screen() != "downloads" {
		t.Fatalf("Screen() after first Tab = %q, want %q", m.Screen(), "downloads")
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.Screen() != "servers" {
		t.Fatalf("Screen() after second Tab = %q, want %q", m.Screen(), "servers")
	}
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.Screen() != "search" {
		t.Fatalf("Screen() after third Tab = %q, want %q", m.Screen(), "search")
	}
}

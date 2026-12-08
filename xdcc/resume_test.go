package xdcc

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xdcc-cli/logx"
)

// Integration tests for docs/DESIGN-resume-and-source-selection.md §6.
// They only use the local fake server.

func payload(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(int64(n))).Read(b)
	return b
}

func init() { logx.SetQuiet(true) }

// run starts a transfer and returns its terminal event.
func run(t *testing.T, cfg Config) TransferEvent {
	t.Helper()
	if cfg.Ctx == nil {
		cfg.Ctx = context.Background()
	}
	if cfg.WaitForSend == 0 {
		cfg.WaitForSend = 10 * time.Second
	}
	tr := NewTransfer(cfg)
	if err := tr.Start(); err != nil {
		if cfg.Part != nil {
			cfg.Part.Release()
		}
		t.Fatalf("start: %v", err)
	}
	timeout := time.After(60 * time.Second)
	for {
		select {
		case e := <-tr.PollEvents():
			switch e.(type) {
			case *TransferCompletedEvent, *TransferAbortedEvent, *TransferInterruptedEvent:
				return e
			}
		case <-timeout:
			t.Fatal("transfer did not finish")
		}
	}
}

func lockedPart(t *testing.T, dir, name string) *PartFile {
	t.Helper()
	p, err := AcquirePart(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return fi.Size()
}

const testName = "test file.bin"

// interruptAfter cancels the context once the .part reaches min bytes.
func interruptAfter(t *testing.T, path string, min int64) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for ctx.Err() == nil {
			if fileSize(path) >= min {
				cancel()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return ctx, cancel
}

// T-3 + T-4: interrupt, then resume from another bot.
func TestInterruptThenResumeFromAnotherBot(t *testing.T) {
	data := payload(3*1024*1024 + 77)
	srv := newFakeServer(t,
		&fakeBot{Name: "SlowBot", Data: data, BytesPerSec: 1024 * 1024},
		&fakeBot{Name: "FastBot", Data: data},
	)
	dir := t.TempDir()
	part := filepath.Join(dir, testName+".part")

	// T-3: interrupt during receive
	ctx, cancel := interruptAfter(t, part, 1024*1024)
	defer cancel()
	ev := run(t, Config{File: srv.url("SlowBot"), OutPath: dir, Ctx: ctx, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	ie, ok := ev.(*TransferInterruptedEvent)
	if !ok || ie.Session == nil {
		t.Fatalf("expected interrupted with session, got %#v", ev)
	}
	got := fileSize(part)
	if got < 1024*1024 || got >= int64(len(data)) || got != ie.Session.Position {
		t.Fatalf(".part size %d, session position %d", got, ie.Session.Position)
	}
	if _, err := os.Stat(filepath.Join(dir, testName)); err == nil {
		t.Fatal("final file must not exist after an interrupt")
	}
	meta, err := (&PartFile{Dir: dir, Name: testName}).ReadMeta()
	if err != nil || meta.ExpectedSize != int64(len(data)) || len(meta.Sessions) != 1 || meta.Sessions[0].Result != "interrupted" {
		t.Fatalf("sidecar after interrupt: %+v, %v", meta, err)
	}

	// T-4: resume from another bot
	ev = run(t, Config{File: srv.url("FastBot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	ce, ok := ev.(*TransferCompletedEvent)
	if !ok {
		t.Fatalf("expected completed, got %#v", ev)
	}
	if ce.Session.Offset != got {
		t.Errorf("resumed at %d, want %d", ce.Session.Offset, got)
	}
	if srv.resumeCount() != 1 {
		t.Errorf("DCC RESUME sent %d times", srv.resumeCount())
	}
	final, _ := os.ReadFile(filepath.Join(dir, testName))
	if !bytes.Equal(final, data) {
		t.Fatalf("final file differs from the source (%d vs %d bytes)", len(final), len(data))
	}
	for _, f := range []string{part, part + ".json", part + ".lock"} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s should have been removed", filepath.Base(f))
		}
	}
}

// T-5: the bot ignores DCC RESUME.
func TestResumeIgnored(t *testing.T) {
	data := payload(512 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data, IgnoreResume: true})
	dir := t.TempDir()
	writePartial(t, dir, data[:1000], int64(len(data)))

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName), WaitAccept: time.Second})
	ae, ok := ev.(*TransferAbortedEvent)
	if !ok || !contains(ae.Error, "does not support resume") {
		t.Fatalf("expected abort for missing ACCEPT, got %#v", ev)
	}
	if fileSize(filepath.Join(dir, testName+".part")) != 1000 {
		t.Error(".part must be unchanged")
	}
}

// T-6: the offered size differs from the one the .part was started for.
func TestResumeSizeMismatch(t *testing.T) {
	data := payload(512 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	dir := t.TempDir()
	writePartial(t, dir, data[:1000], int64(len(data))+1)

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	ae, ok := ev.(*TransferAbortedEvent)
	if !ok || !contains(ae.Error, "size mismatch") {
		t.Fatalf("expected size mismatch, got %#v", ev)
	}
	if srv.resumeCount() != 0 {
		t.Error("no DCC RESUME must be sent on a size mismatch")
	}
	if fileSize(filepath.Join(dir, testName+".part")) != 1000 {
		t.Error(".part must be unchanged")
	}
}

// T-7: --restart discards the partial download.
func TestRestart(t *testing.T) {
	data := payload(256 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	dir := t.TempDir()
	writePartial(t, dir, bytes.Repeat([]byte{'x'}, 1000), int64(len(data))+5)

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName), Restart: true})
	if _, ok := ev.(*TransferCompletedEvent); !ok {
		t.Fatalf("expected completed, got %#v", ev)
	}
	final, _ := os.ReadFile(filepath.Join(dir, testName))
	if !bytes.Equal(final, data) || srv.resumeCount() != 0 {
		t.Fatal("restart must download the whole file from zero")
	}
}

// T-8: the same target cannot be locked twice (even within one process).
func TestLock(t *testing.T) {
	dir := t.TempDir()
	p := lockedPart(t, dir, testName)
	_, err := AcquirePart(dir, testName)
	var le *ErrLocked
	if !errors.As(err, &le) || le.PID == "unknown" {
		t.Fatalf("expected ErrLocked with PID, got %v", err)
	}
	p.Release()
	q, err := AcquirePart(dir, testName)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	q.Release()
}

// T-9: a complete .part is finalized without a DCC connection.
func TestPartAlreadyComplete(t *testing.T) {
	data := payload(64 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	dir := t.TempDir()
	writePartial(t, dir, data, int64(len(data)))

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	if _, ok := ev.(*TransferCompletedEvent); !ok {
		t.Fatalf("expected completed, got %#v", ev)
	}
	time.Sleep(100 * time.Millisecond)
	srv.mu.Lock()
	sessions := srv.dccSessions
	srv.mu.Unlock()
	if sessions != 0 {
		t.Errorf("%d DCC connections, want 0", sessions)
	}
	final, _ := os.ReadFile(filepath.Join(dir, testName))
	if !bytes.Equal(final, data) {
		t.Fatal("final file differs")
	}
}

// T-10: the final file already exists with the offered size.
func TestAlreadyDownloaded(t *testing.T) {
	data := payload(64 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, testName), data, 0o644)

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	ce, ok := ev.(*TransferCompletedEvent)
	if !ok || !ce.AlreadyDone {
		t.Fatalf("expected already done, got %#v", ev)
	}

	// different size: refuse, never overwrite
	os.WriteFile(filepath.Join(dir, testName), data[:10], 0o644)
	ev = run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	if ae, ok := ev.(*TransferAbortedEvent); !ok || !contains(ae.Error, "refusing to overwrite") {
		t.Fatalf("expected refusal, got %#v", ev)
	}
	if fileSize(filepath.Join(dir, testName)) != 10 {
		t.Fatal("existing file was modified")
	}
}

// T-11: --for is a context deadline and behaves like an interrupt.
func TestTimedTrial(t *testing.T) {
	data := payload(4 * 1024 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data, BytesPerSec: 1024 * 1024})
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, Ctx: ctx, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	ie, ok := ev.(*TransferInterruptedEvent)
	if !ok || ie.Session == nil || ie.Session.Position <= 0 || ie.Session.Position >= int64(len(data)) {
		t.Fatalf("expected interrupted mid-transfer, got %#v", ev)
	}
	if fileSize(filepath.Join(dir, testName+".part")) != ie.Session.Position {
		t.Fatal(".part size does not match the session position")
	}
}

// The bot offers a different file than the requested group.
func TestNameMismatch(t *testing.T) {
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: payload(1024), FileName: "other.bin"})
	dir := t.TempDir()
	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	if ae, ok := ev.(*TransferAbortedEvent); !ok || !contains(ae.Error, "instead of") {
		t.Fatalf("expected name mismatch, got %#v", ev)
	}
}

// A .part without metadata is refused.
func TestPartWithoutMetadata(t *testing.T) {
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: payload(1024)})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, testName+".part"), []byte("abc"), 0o644)
	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	if ae, ok := ev.(*TransferAbortedEvent); !ok || !contains(ae.Error, "without metadata") {
		t.Fatalf("expected refusal, got %#v", ev)
	}
}

// A raw URL (no expected name) locks the target after the DCC SEND.
func TestRawURLDownload(t *testing.T) {
	data := payload(100 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	dir := t.TempDir()
	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir})
	if _, ok := ev.(*TransferCompletedEvent); !ok {
		t.Fatalf("expected completed, got %#v", ev)
	}
	final, _ := os.ReadFile(filepath.Join(dir, testName))
	if !bytes.Equal(final, data) {
		t.Fatal("final file differs")
	}
}

// The bot closes early: the partial data is kept for a later resume.
func TestBotClosesEarly(t *testing.T) {
	data := payload(512 * 1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data, StopAfter: 100 * 1024})
	dir := t.TempDir()
	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, ExpectedName: testName, Part: lockedPart(t, dir, testName)})
	if _, ok := ev.(*TransferAbortedEvent); !ok {
		t.Fatalf("expected abort, got %#v", ev)
	}
	if fileSize(filepath.Join(dir, testName+".part")) != 100*1024 {
		t.Fatal("partial data not kept")
	}
	meta, err := (&PartFile{Dir: dir, Name: testName}).ReadMeta()
	if err != nil || meta.Sessions[0].Result != "failed" {
		t.Fatalf("sidecar: %+v %v", meta, err)
	}
}

func writePartial(t *testing.T, dir string, data []byte, expected int64) {
	t.Helper()
	p := &PartFile{Dir: dir, Name: testName}
	if err := os.WriteFile(p.PartPath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteMeta(&Sidecar{FileName: testName, ExpectedSize: expected, Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func contains(s, sub string) bool { return bytes.Contains([]byte(s), []byte(sub)) }

// T-12: acks wrap modulo 2^32 for files over 4 GB.
func TestAckWrap(t *testing.T) {
	buf := make([]byte, 4)
	dccAck(buf, 5*1024*1024*1024+7) // 5 GiB + 7
	if got := uint32(buf[0])<<24 | uint32(buf[1])<<16 | uint32(buf[2])<<8 | uint32(buf[3]); got != uint32((5*1024*1024*1024+7)&0xFFFFFFFF) {
		t.Errorf("ack = %d", got)
	}
}

func TestParseDCCAccept(t *testing.T) {
	name, port, pos, err := parseDCCAccept(`ACCEPT "a b.iso" 5000 6000000000`)
	if err != nil || name != "a b.iso" || port != 5000 || pos != 6000000000 {
		t.Errorf("got %q %d %d %v", name, port, pos, err)
	}
	if _, _, _, err := parseDCCAccept("ACCEPT file.ext 5000"); err == nil {
		t.Error("expected error on missing position")
	}
	if got := dccResumeArgs("a b.iso", 5000, 42); got != `RESUME "a b.iso" 5000 42` {
		t.Errorf("dccResumeArgs = %s", got)
	}
	if got := dccResumeArgs("a.iso", 5000, 42); got != "RESUME a.iso 5000 42" {
		t.Errorf("dccResumeArgs = %s", got)
	}
}

func TestMatchFileName(t *testing.T) {
	cases := []struct {
		offered, expected, ext string
		ok                     bool
	}{
		{"a b.iso", "a b.iso", "", true},
		{"A_B.iso", "a b.iso", "", true},
		{"[ x ] Some_Name_2026_x265.mkv", "[ x ] Some Name 2026 x265", ".mkv", true},
		{"Some.Name.2026.mkv", "Some Name 2026", ".mkv", true},
		{"other.mkv", "Some Name", "", false},
		{"Some Name 2.mkv", "Some Name", "", false},
	}
	for _, c := range cases {
		ext, ok := matchFileName(c.offered, c.expected)
		if ext != c.ext || ok != c.ok {
			t.Errorf("matchFileName(%q, %q) = %q, %v", c.offered, c.expected, ext, ok)
		}
	}
}

// The index lists the name without extension and with spaces; the bot sends
// underscores and an extension. Download, then resume from another bot.
func TestIndexNameWithoutExtension(t *testing.T) {
	const indexed = "Some Name 2026"
	data := payload(2*1024*1024 + 3)
	srv := newFakeServer(t,
		&fakeBot{Name: "SlowBot", Data: data, FileName: "Some_Name_2026.mkv", BytesPerSec: 1024 * 1024},
		&fakeBot{Name: "FastBot", Data: data, FileName: "Some.Name.2026.mkv"},
	)
	dir := t.TempDir()
	part := filepath.Join(dir, indexed+".part")
	ctx, cancel := interruptAfter(t, part, 512*1024)
	defer cancel()
	ev := run(t, Config{File: srv.url("SlowBot"), OutPath: dir, Ctx: ctx, ExpectedName: indexed, Part: lockedPart(t, dir, indexed)})
	if _, ok := ev.(*TransferInterruptedEvent); !ok {
		t.Fatalf("expected interrupted, got %#v", ev)
	}
	ev = run(t, Config{File: srv.url("FastBot"), OutPath: dir, ExpectedName: indexed, Part: lockedPart(t, dir, indexed)})
	ce, ok := ev.(*TransferCompletedEvent)
	if !ok || ce.Session.Offset == 0 {
		t.Fatalf("expected resumed completion, got %#v", ev)
	}
	final, _ := os.ReadFile(filepath.Join(dir, indexed+".mkv"))
	if !bytes.Equal(final, data) {
		t.Fatal("final file missing or different")
	}
}

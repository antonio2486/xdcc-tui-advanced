package xdcc

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xdcc-cli/accounts"
	"xdcc-cli/logx"
)

func authServer(t *testing.T, data []byte) *fakeServer {
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	srv.Accounts = map[string]string{"mynick": "s3cret"}
	srv.RegisteredOnly = true
	return srv
}

// A channel for registered nicks: identify first, then join and download.
func TestNickServIdentifyThenDownload(t *testing.T) {
	data := payload(64 * 1024)
	srv := authServer(t, data)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	logx.Open(logPath)
	defer logx.Close()

	ev := run(t, Config{File: srv.url("Bot"), OutPath: dir, Account: &accounts.Account{Nick: "mynick", Password: "s3cret"}})
	if _, ok := ev.(*TransferCompletedEvent); !ok {
		t.Fatalf("expected completed, got %#v", ev)
	}
	final, _ := os.ReadFile(filepath.Join(dir, testName))
	if !bytes.Equal(final, data) {
		t.Fatal("final file differs")
	}
	logx.Close()
	if log, _ := os.ReadFile(logPath); strings.Contains(string(log), "s3cret") {
		t.Fatal("the password was written to the log")
	}
}

func TestNickServWrongPassword(t *testing.T) {
	srv := authServer(t, payload(1024))
	ev := run(t, Config{File: srv.url("Bot"), OutPath: t.TempDir(), Account: &accounts.Account{Nick: "mynick", Password: "wrong"}})
	if ae, ok := ev.(*TransferAbortedEvent); !ok || !strings.Contains(ae.Error, "NickServ refused") || strings.Contains(ae.Error, "wrong") {
		t.Fatalf("expected a NickServ refusal without the password, got %#v", ev)
	}
}

// Without an account the 477 error is reported as before.
func TestRegisteredOnlyWithoutAccount(t *testing.T) {
	srv := authServer(t, payload(1024))
	ev := run(t, Config{File: srv.url("Bot"), OutPath: t.TempDir()})
	if ae, ok := ev.(*TransferAbortedEvent); !ok || !strings.Contains(ae.Error, "registered with NickServ") {
		t.Fatalf("expected 477 abort, got %#v", ev)
	}
}

// NickServ never answers: join anyway after the timeout.
func TestNickServSilentJoinsAfterTimeout(t *testing.T) {
	data := payload(1024)
	srv := newFakeServer(t, &fakeBot{Name: "Bot", Data: data})
	srv.SilentNickServ = true
	start := time.Now()
	ev := run(t, Config{File: srv.url("Bot"), OutPath: t.TempDir(), Account: &accounts.Account{Nick: "mynick", Password: "x"}, IdentifyTimeout: 300 * time.Millisecond})
	if _, ok := ev.(*TransferCompletedEvent); !ok {
		t.Fatalf("expected completed, got %#v", ev)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("joined before the identify timeout")
	}
}

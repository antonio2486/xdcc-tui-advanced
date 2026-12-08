package accounts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadAndLookup(t *testing.T) {
	p := write(t, `{"IRC.Example.net": {"nick": "me", "password": "pw"}}`, 0o600)
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"irc.example.net", "irc.example.net:6697", "IRC.EXAMPLE.NET"} {
		if a := s.For(n); a == nil || a.Nick != "me" || a.Password != "pw" {
			t.Errorf("For(%q) = %v", n, a)
		}
	}
	if s.For("other.net") != nil {
		t.Error("unexpected account for other.net")
	}
}

func TestMissingFileIsEmpty(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || len(s) != 0 {
		t.Fatalf("got %v, %v", s, err)
	}
}

func TestRefusesOpenPermissions(t *testing.T) {
	p := write(t, `{"a": {"nick": "me", "password": "pw"}}`, 0o644)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("expected a permission error, got %v", err)
	}
}

func TestRejectsIncompleteEntries(t *testing.T) {
	p := write(t, `{"a": {"nick": "me"}}`, 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("expected an error for a missing password")
	}
}

func TestStringHidesPassword(t *testing.T) {
	a := Account{Nick: "me", Password: "secret"}
	if strings.Contains(a.String(), "secret") || strings.Contains(fmtV(a), "secret") {
		t.Fatal("password leaked by String")
	}
}

func fmtV(a Account) string { return a.String() }

package servers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultPathHonoursXDGConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	want := filepath.Join(dir, "xdcc-cli", "servers.json")
	if got := DefaultPath(); got != want {
		t.Errorf("DefaultPath() = %q, want %q", got, want)
	}

	t.Setenv("XDG_CONFIG_HOME", "")
	got := DefaultPath()
	suffix := filepath.Join(".config", "xdcc-cli", "servers.json")
	if !strings.HasSuffix(got, suffix) {
		t.Errorf("DefaultPath() with empty XDG_CONFIG_HOME = %q, want suffix %q", got, suffix)
	}
}

func TestLoadMissingFileReturnsEmptyList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.json")

	l, err := Load(path)
	if err != nil {
		t.Fatalf("Load(missing) returned error: %v", err)
	}
	if l == nil {
		t.Fatal("Load(missing) returned nil *List")
	}
	if l.Version != 1 {
		t.Errorf("Version = %d, want 1", l.Version)
	}
	if len(l.Servers) != 0 {
		t.Errorf("len(Servers) = %d, want 0", len(l.Servers))
	}
}

func TestLoadRefusesInsecurePermissions(t *testing.T) {
	for _, perm := range []os.FileMode{0o644, 0o640, 0o604} {
		path := filepath.Join(t.TempDir(), "servers.json")
		if err := os.WriteFile(path, []byte(`{"version":1,"servers":[]}`), perm); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Chmod(path, perm); err != nil {
			t.Fatalf("Chmod(%o): %v", perm, err)
		}

		_, err := Load(path)
		if err == nil {
			t.Fatalf("Load with mode %04o succeeded, want error", perm)
		}
		if !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("Load(%04o) error = %q, want it to mention \"chmod 600\"", perm, err.Error())
		}
	}
}

func TestSaveAtomicMode0600AndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "servers.json")
	seen := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)

	orig := &List{
		Version: 1,
		Servers: []Server{
			{
				Host:        "irc.example.net",
				Port:        6697,
				TLS:         "auto",
				Nick:        "mynick",
				Password:    "secret",
				Autoconnect: true,
				Uses:        12,
				LastSeen:    seen,
			},
			{
				// Nick with empty password is valid in servers.json (S-1).
				Host:        "irc.nopass.org",
				Port:        6667,
				TLS:         "off",
				Nick:        "justnick",
				Password:    "",
				Autoconnect: false,
				Uses:        3,
				LastSeen:    seen,
			},
		},
	}

	if err := Save(path, orig); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Mode must be 0600.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %04o, want 0600", perm)
	}

	// No leftover temp files in directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "servers.json" {
		t.Errorf("unexpected files in dir after atomic Save: %v", entries)
	}

	// Verify exact S-1 JSON field names.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("Unmarshal raw JSON: %v", err)
	}
	for _, key := range []string{"version", "servers"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("top-level JSON missing key %q", key)
		}
	}
	arr, ok := doc["servers"].([]any)
	if !ok || len(arr) != 2 {
		t.Fatalf("JSON servers field = %T (len %d), want 2-element array", doc["servers"], len(arr))
	}
	firstObj := arr[0].(map[string]any)
	for _, key := range []string{"host", "port", "tls", "nick", "password", "autoconnect", "uses", "last_seen"} {
		if _, ok := firstObj[key]; !ok {
			t.Errorf("server JSON object missing key %q", key)
		}
	}

	// Round-trip via Load.
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Version != 1 || len(loaded.Servers) != 2 {
		t.Fatalf("loaded = %+v, want Version=1 and 2 servers", loaded)
	}
	for i, want := range orig.Servers {
		got := loaded.Servers[i]
		if got.Host != want.Host ||
			got.Port != want.Port ||
			got.TLS != want.TLS ||
			got.Nick != want.Nick ||
			got.Password != want.Password ||
			got.Autoconnect != want.Autoconnect ||
			got.Uses != want.Uses ||
			!got.LastSeen.Equal(want.LastSeen) {
			t.Errorf("server[%d] round-trip mismatch:\ngot:  %+v\nwant: %+v", i, got, want)
		}
	}
}

func TestListGetPutRemove(t *testing.T) {
	l := &List{Version: 1}

	l.Put(Server{Host: "IRC.Example.Net:6667", Port: 6667, TLS: "auto", Nick: "alice"})
	if len(l.Servers) != 1 {
		t.Fatalf("len(Servers) = %d, want 1", len(l.Servers))
	}
	if l.Servers[0].Host != "irc.example.net" {
		t.Errorf("stored Host = %q, want normalized %q", l.Servers[0].Host, "irc.example.net")
	}

	// Get by host and host:port, case-insensitive.
	for _, query := range []string{"irc.example.net", "IRC.EXAMPLE.NET", "IRC.Example.Net:6697"} {
		s := l.Get(query)
		if s == nil || s.Nick != "alice" {
			t.Errorf("Get(%q) = %+v, want alice", query, s)
		}
	}
	if s := l.Get("unknown.net"); s != nil {
		t.Errorf("Get(unknown) = %+v, want nil", s)
	}

	// Put with same host (different port/case) replaces in place without duplicating.
	l.Put(Server{Host: "IRC.EXAMPLE.NET", Port: 6697, TLS: "on", Nick: "alice"})
	if len(l.Servers) != 1 {
		t.Fatalf("len(Servers) after replace = %d, want 1", len(l.Servers))
	}
	if got := l.Get("irc.example.net"); got == nil || got.Port != 6697 || got.TLS != "on" {
		t.Errorf("after replace, Get = %+v, want Port=6697 TLS=on", got)
	}

	// Remove by host:port, case-insensitive.
	if !l.Remove("IRC.EXAMPLE.NET:6697") {
		t.Fatal("Remove(existing) = false, want true")
	}
	if l.Get("irc.example.net") != nil || len(l.Servers) != 0 {
		t.Fatalf("server still present after Remove: %+v", l.Servers)
	}
	if l.Remove("irc.example.net") {
		t.Error("Remove(missing) = true, want false")
	}
}

func TestMergeFromResults(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)

	l := &List{
		Version: 1,
		Servers: []Server{
			{
				Host:        "irc.existing.net",
				Port:        6697,
				TLS:         "on",
				Nick:        "myuser",
				Password:    "mypw",
				Autoconnect: false,
				Uses:        5,
				LastSeen:    t0,
			},
			{
				Host:        "irc.untouched.org",
				Port:        6667,
				TLS:         "auto",
				Autoconnect: true,
				Uses:        2,
				LastSeen:    t0,
			},
		},
	}

	added := l.MergeFromResults([]string{
		"IRC.EXISTING.NET:6667",
		"irc.existing.net", // duplicate in same call -> must count once
		"irc.newdefault.net",
		"IRC.NEWDEFAULT.NET:7000", // duplicate new host in same call -> must count once
		"irc.newport.org:6697",
	}, t1)

	if added != 2 {
		t.Errorf("added = %d, want 2", added)
	}
	if len(l.Servers) != 4 {
		t.Fatalf("len(Servers) = %d, want 4 (nothing removed)", len(l.Servers))
	}

	// Existing host: uses+1, last_seen updated, settings preserved.
	ex := l.Get("irc.existing.net")
	if ex == nil {
		t.Fatal("irc.existing.net missing")
	}
	if ex.Uses != 6 || !ex.LastSeen.Equal(t1) {
		t.Errorf("existing Uses/LastSeen = %d / %v, want 6 / %v", ex.Uses, ex.LastSeen, t1)
	}
	if ex.Port != 6697 || ex.TLS != "on" || ex.Nick != "myuser" || ex.Password != "mypw" || ex.Autoconnect != false {
		t.Errorf("existing settings were overwritten: %+v", ex)
	}

	// Untouched host: kept as-is.
	un := l.Get("irc.untouched.org")
	if un == nil || un.Uses != 2 || !un.LastSeen.Equal(t0) {
		t.Errorf("untouched host changed: %+v", un)
	}

	// New host without port: default 6667, tls auto, autoconnect true, uses 1, last_seen t1.
	nd := l.Get("irc.newdefault.net")
	if nd == nil {
		t.Fatal("irc.newdefault.net missing")
	}
	if nd.Port != 6667 || nd.TLS != "auto" || !nd.Autoconnect || nd.Uses != 1 || !nd.LastSeen.Equal(t1) {
		t.Errorf("newdefault = %+v, want port=6667 tls=auto autoconnect=true uses=1 last_seen=%v", nd, t1)
	}

	// New host with explicit port: port 6697.
	np := l.Get("irc.newport.org")
	if np == nil {
		t.Fatal("irc.newport.org missing")
	}
	if np.Port != 6697 || np.TLS != "auto" || !np.Autoconnect || np.Uses != 1 || !np.LastSeen.Equal(t1) {
		t.Errorf("newport = %+v, want port=6697 tls=auto autoconnect=true uses=1 last_seen=%v", np, t1)
	}
}

func TestSortedOrdersByUsesDescThenHostAsc(t *testing.T) {
	l := &List{
		Version: 1,
		Servers: []Server{
			{Host: "irc.zeta.net", Uses: 5},
			{Host: "irc.alpha.net", Uses: 5},
			{Host: "irc.top.net", Uses: 20},
			{Host: "irc.rare.net", Uses: 1},
		},
	}

	got := l.Sorted()
	wantHosts := []string{"irc.top.net", "irc.alpha.net", "irc.zeta.net", "irc.rare.net"}
	if len(got) != len(wantHosts) {
		t.Fatalf("len(Sorted()) = %d, want %d", len(got), len(wantHosts))
	}
	for i, want := range wantHosts {
		if got[i].Host != want {
			t.Errorf("Sorted()[%d].Host = %q, want %q", i, got[i].Host, want)
		}
	}
}

func TestMigrateAccounts(t *testing.T) {
	// Missing accounts.json -> empty list, migrated=false, err=nil.
	missing := filepath.Join(t.TempDir(), "accounts.json")
	l, migrated, err := MigrateAccounts(missing)
	if err != nil {
		t.Fatalf("MigrateAccounts(missing) error: %v", err)
	}
	if migrated {
		t.Error("MigrateAccounts(missing) migrated = true, want false")
	}
	if l == nil || len(l.Servers) != 0 {
		t.Errorf("MigrateAccounts(missing) list = %+v, want empty list", l)
	}

	// Existing accounts.json -> imported with defaults; original file untouched.
	accPath := filepath.Join(t.TempDir(), "accounts.json")
	accJSON := `{
  "IRC.Example.Net": {"nick": "alice", "password": "secret"},
  "irc.nopass.org": {"nick": "bob", "password": ""}
}`
	if err := os.WriteFile(accPath, []byte(accJSON), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	l, migrated, err = MigrateAccounts(accPath)
	if err != nil {
		t.Fatalf("MigrateAccounts(existing) error: %v", err)
	}
	if !migrated {
		t.Fatal("MigrateAccounts(existing) migrated = false, want true")
	}
	if len(l.Servers) != 2 {
		t.Fatalf("len(Servers) = %d, want 2", len(l.Servers))
	}

	alice := l.Get("irc.example.net")
	if alice == nil || alice.Nick != "alice" || alice.Password != "secret" ||
		alice.Port != 6667 || alice.TLS != "auto" || !alice.Autoconnect {
		t.Errorf("migrated alice = %+v, want nick=alice password=secret port=6667 tls=auto autoconnect=true", alice)
	}
	bob := l.Get("irc.nopass.org")
	if bob == nil || bob.Nick != "bob" || bob.Password != "" ||
		bob.Port != 6667 || bob.TLS != "auto" || !bob.Autoconnect {
		t.Errorf("migrated bob = %+v, want nick=bob password=\"\" port=6667 tls=auto autoconnect=true", bob)
	}

	// Original accounts.json must still exist.
	if _, err := os.Stat(accPath); err != nil {
		t.Errorf("accounts.json should be left untouched, stat error: %v", err)
	}
}

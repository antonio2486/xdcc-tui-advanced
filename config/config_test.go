package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSaveAndDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c", "config.json")
	c, err := Load(p)
	if err != nil || c.DownloadDir != "" {
		t.Fatalf("missing file: %+v %v", c, err)
	}
	t.Setenv("XDG_DOWNLOAD_DIR", "/srv/dl")
	if got := c.DownloadDirOrDefault(); got != "/srv/dl" {
		t.Errorf("default = %q", got)
	}
	c.DownloadDir = "/data/xdcc"
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	c2, err := Load(p)
	if err != nil || c2.DownloadDirOrDefault() != "/data/xdcc" {
		t.Fatalf("round trip: %+v %v", c2, err)
	}
}

func TestExpandHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := ExpandHome("~/x"); got != filepath.Join(home, "x") {
		t.Errorf("got %q", got)
	}
	if got := ExpandHome("/abs"); got != "/abs" {
		t.Errorf("got %q", got)
	}
}

func TestCompleteDir(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"movies", "music", "docs"} {
		os.Mkdir(filepath.Join(d, n), 0o755)
	}
	os.WriteFile(filepath.Join(d, "mfile"), nil, 0o644) // files are ignored

	out, cands := CompleteDir(d + "/m")
	if out != d+"/m" || len(cands) != 2 {
		t.Errorf("ambiguous: %q %v", out, cands)
	}
	out, _ = CompleteDir(d + "/mov")
	if out != d+"/movies/" {
		t.Errorf("unique: %q", out)
	}
	out, cands = CompleteDir(d + "/zzz")
	if out != d+"/zzz" || len(cands) != 0 {
		t.Errorf("none: %q %v", out, cands)
	}
}

func TestFreeSpace(t *testing.T) {
	n, err := FreeSpace(t.TempDir())
	if err != nil || n <= 0 {
		t.Fatalf("FreeSpace = %d, %v", n, err)
	}
}

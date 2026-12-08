package history

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAppendLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x", "history.json")
	if l, err := Load(p); err != nil || len(l) != 0 {
		t.Fatalf("empty: %v %v", l, err)
	}
	now := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	for _, n := range []string{"a.iso", "b.iso"} {
		if err := Append(p, Entry{Name: n, Size: 10, CompletedAt: now, Duration: time.Minute, Network: "irc.x.net", Bot: "Bot"}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := Load(p)
	if err != nil || len(l) != 2 || l[1].Name != "b.iso" || !l[0].CompletedAt.Equal(now) || l[0].Duration != time.Minute {
		t.Fatalf("got %+v %v", l, err)
	}
}

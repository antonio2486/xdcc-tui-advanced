package results

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseSelector(t *testing.T) {
	cases := map[string][]Selection{
		"3":       {{3, 0}},
		"03":      {{3, 0}},
		"3:2":     {{3, 2}},
		"03:02":   {{3, 2}},
		"1-3":     {{1, 0}, {2, 0}, {3, 0}},
		"1,3,7":   {{1, 0}, {3, 0}, {7, 0}},
		"1-2,2,8": {{1, 0}, {2, 0}, {2, 0}, {8, 0}},
	}
	for in, want := range cases {
		got, err := ParseSelector(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseSelector(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"0", "5-3", "-", "1-", ",", "1-99999", "1-3:2", "1,2:1", "3:0", "3:", "3:x"} {
		if _, err := ParseSelector(bad); err == nil {
			t.Errorf("ParseSelector(%q): expected error", bad)
		}
	}
}

func TestIsSelector(t *testing.T) {
	for _, s := range []string{"3", "03", "1-5", "1,3", "3:2"} {
		if !IsSelector(s) {
			t.Errorf("IsSelector(%q) = false", s)
		}
	}
	for _, s := range []string{"", "irc://a/b/c/1", "abc"} {
		if IsSelector(s) {
			t.Errorf("IsSelector(%q) = true", s)
		}
	}
}

func TestFormatID(t *testing.T) {
	if got := FormatID(3, 12); got != "03" {
		t.Errorf("FormatID(3, 12) = %q", got)
	}
	if got := FormatID(3, 150); got != "003" {
		t.Errorf("FormatID(3, 150) = %q", got)
	}
}

func hits() []Hit {
	return []Hit{
		{Name: "b.iso", Size: 1000, URL: "irc://n/#c/Bot2/7", Provider: "xdcc.eu"},
		{Name: "a.iso", Size: 500, URL: "irc://n/#c/Bot1/1", Provider: "xdcc.rocks"},
		{Name: "b.iso", Size: 1000, URL: "irc://n/#c/Bot1/3", Provider: "xdcc.eu"},
		{Name: "b.iso", Size: 1200, URL: "irc://m/#d/Other/9", Provider: "xdcc.rocks"},
		{Name: "B.iso", Size: 1000, URL: "irc://n/#c/Bot3/1", Provider: "xdcc.eu"},
	}
}

func TestGroupHits(t *testing.T) {
	g := GroupHits(hits())
	names := []string{}
	for _, x := range g {
		names = append(names, x.Name)
	}
	// exact, case-sensitive grouping; stable case-insensitive order
	if !reflect.DeepEqual(names, []string{"a.iso", "B.iso", "b.iso"}) {
		t.Fatalf("group names = %v", names)
	}
	b := g[2]
	if b.ID != 3 || len(b.Sources) != 3 {
		t.Fatalf("b.iso group = %+v", b)
	}
	wantURLs := []string{"irc://n/#c/Bot1/3", "irc://n/#c/Bot2/7", "irc://m/#d/Other/9"}
	for i, s := range b.Sources {
		if s.N != i+1 || s.URL != wantURLs[i] {
			t.Errorf("source %d = %+v, want url %s", i+1, s, wantURLs[i])
		}
	}
	if b.Size != 1000 || !b.Inconsistent {
		t.Errorf("b.iso size=%d inconsistent=%v", b.Size, b.Inconsistent)
	}
	if g[0].Inconsistent {
		t.Errorf("a.iso should be consistent")
	}
}

func TestFiltersAndSource(t *testing.T) {
	contains := func(name string, kw []string) bool {
		for _, k := range kw {
			if !strings.Contains(strings.ToLower(name), strings.ToLower(k)) {
				return false
			}
		}
		return true
	}
	s := New("iso", false, hits())
	s.Filters = []string{"b."}
	s.ApplyFilters(contains)
	if len(s.Items) != 2 || s.Items[0].ID != 1 || s.Items[0].Name != "B.iso" {
		t.Fatalf("filtered = %+v", s.Items)
	}
	g, err := s.Get(2)
	if err != nil || g.Name != "b.iso" {
		t.Fatalf("Get(2) = %+v, %v", g, err)
	}
	if src, err := g.Source(3); err != nil || src.URL != "irc://m/#d/Other/9" {
		t.Errorf("Source(3) = %+v, %v", src, err)
	}
	if _, err := g.Source(4); err == nil {
		t.Errorf("Source(4): expected error")
	}
	s.Filters = nil
	s.ApplyFilters(contains)
	if len(s.Items) != 3 {
		t.Errorf("reset: %d groups", len(s.Items))
	}
	if got := (&Search{Query: "a", Filters: []string{"b", "c"}}).Describe(); got != `"a" filtered by "b c"` {
		t.Errorf("Describe = %s", got)
	}
}

func TestSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "last.json")
	if _, err := Load(path); err != ErrNoSearch {
		t.Fatalf("Load on missing file: %v", err)
	}
	in := New("iso", true, hits())
	in.Time = in.Time.Round(time.Second)
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	out, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Time.Equal(in.Time) || !reflect.DeepEqual(out.Items, in.Items) || !out.Truncated {
		t.Errorf("round trip mismatch: %+v", out)
	}
}

func TestLoadOldFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.json")
	os.WriteFile(path, []byte(`{"query":"x","items":[{"id":1,"name":"a","size":1,"url":"irc://n/#c/B/1"}]}`), 0o644)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "format changed") {
		t.Errorf("old format: %v", err)
	}
}

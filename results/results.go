// Package results stores the last search results on disk, so that a later
// "get" can refer to them by their short ID instead of the full irc:// URL.
//
// Results are grouped by exact file name: one group per file, with every bot
// (source) that offers it. See docs/DESIGN-resume-and-source-selection.md.
package results

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// FormatVersion is the current on-disk format. Older files are rejected.
const FormatVersion = 2

// Source is one bot offering a file.
type Source struct {
	N        int    `json:"n"`        // 1-based, stable within the saved search
	URL      string `json:"url"`      // irc://network/#channel/bot/pack
	Size     int64  `json:"size"`     // as indexed (may be rounded)
	Provider string `json:"provider"` // search engine that listed it
}

// Group is a file (exact name) with all its sources.
type Group struct {
	ID           int      `json:"id"`
	Name         string   `json:"name"`
	Size         int64    `json:"size"`         // most common indexed size
	Inconsistent bool     `json:"inconsistent"` // sources disagree on size by > 1%
	Sources      []Source `json:"sources"`
}

// Search is the saved result set of one search.
//
// All holds every group received; Items is the current view after applying
// Filters, and IDs always refer to Items.
type Search struct {
	Version   int       `json:"version"`
	Query     string    `json:"query"`
	Time      time.Time `json:"time"`
	Truncated bool      `json:"truncated,omitempty"`
	Filters   []string  `json:"filters,omitempty"`
	All       []Group   `json:"all"`
	Items     []Group   `json:"items"`
}

// Hit is a single search result before grouping.
type Hit struct {
	Name     string
	Size     int64
	URL      string
	Provider string
}

// GroupHits groups hits by exact file name. Groups are sorted by name
// (case-insensitive), sources by provider, then URL, so numbering is stable.
func GroupHits(hits []Hit) []Group {
	byName := map[string]*Group{}
	var order []string
	for _, h := range hits {
		g, ok := byName[h.Name]
		if !ok {
			g = &Group{Name: h.Name}
			byName[h.Name] = g
			order = append(order, h.Name)
		}
		g.Sources = append(g.Sources, Source{URL: h.URL, Size: h.Size, Provider: h.Provider})
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := strings.ToLower(order[i]), strings.ToLower(order[j])
		if a != b {
			return a < b
		}
		return order[i] < order[j]
	})

	groups := make([]Group, 0, len(order))
	for i, name := range order {
		g := byName[name]
		sort.SliceStable(g.Sources, func(a, b int) bool {
			sa, sb := g.Sources[a], g.Sources[b]
			if sa.Provider != sb.Provider {
				return sa.Provider < sb.Provider
			}
			return strings.ToLower(sa.URL) < strings.ToLower(sb.URL)
		})
		for n := range g.Sources {
			g.Sources[n].N = n + 1
		}
		g.Size, g.Inconsistent = representativeSize(g.Sources)
		g.ID = i + 1
		groups = append(groups, *g)
	}
	return groups
}

// representativeSize returns the most common known size and whether the
// known sizes differ by more than 1%.
func representativeSize(sources []Source) (int64, bool) {
	count := map[int64]int{}
	var min, max int64 = -1, -1
	for _, s := range sources {
		if s.Size <= 0 {
			continue
		}
		count[s.Size]++
		if min < 0 || s.Size < min {
			min = s.Size
		}
		if s.Size > max {
			max = s.Size
		}
	}
	if len(count) == 0 {
		return -1, false
	}
	var best int64
	bestN := 0
	for size, n := range count {
		if n > bestN || (n == bestN && size > best) {
			best, bestN = size, n
		}
	}
	return best, float64(max-min) > 0.01*float64(max)
}

// New builds a saved search from raw hits.
func New(query string, truncated bool, hits []Hit) *Search {
	groups := GroupHits(hits)
	return &Search{
		Version:   FormatVersion,
		Query:     query,
		Time:      time.Now(),
		Truncated: truncated,
		All:       groups,
		Items:     append([]Group(nil), groups...),
	}
}

// Describe returns a short description such as `"ubuntu" filtered by "yes"`.
func (s *Search) Describe() string {
	d := fmt.Sprintf("%q", s.Query)
	if len(s.Filters) > 0 {
		d += fmt.Sprintf(" filtered by %q", strings.Join(s.Filters, " "))
	}
	return d
}

// ApplyFilters rebuilds Items from All, keeping the groups whose name matches
// every filter keyword according to match, and renumbers the IDs from 1.
func (s *Search) ApplyFilters(match func(name string, keywords []string) bool) {
	s.Items = nil
	for _, g := range s.All {
		if len(s.Filters) == 0 || match(g.Name, s.Filters) {
			g.ID = len(s.Items) + 1
			s.Items = append(s.Items, g)
		}
	}
}

// ErrNoSearch is returned when no saved search exists yet.
var ErrNoSearch = errors.New("no saved search: run 'xdcc search <keywords>' first")

// DefaultPath returns $XDG_CACHE_HOME/xdcc-cli/last-search.json
// or ~/.cache/xdcc-cli/last-search.json.
func DefaultPath() string {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "last-search.json"
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "xdcc-cli", "last-search.json")
}

// Save writes the search atomically (temp file + rename).
func Save(path string, s *Search) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	s.Version = FormatVersion
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads the saved search.
func Load(path string) (*Search, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoSearch
	}
	if err != nil {
		return nil, err
	}
	s := &Search{}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("corrupted search file %s: %v", path, err)
	}
	if s.Version != FormatVersion {
		return nil, errors.New("the saved search format changed: run 'xdcc search <keywords>' again")
	}
	return s, nil
}

// IDWidth returns how many digits IDs are padded to (at least 2: 01, 02...).
func IDWidth(n int) int {
	w := len(strconv.Itoa(n))
	if w < 2 {
		w = 2
	}
	return w
}

// FormatID pads an ID with zeros, e.g. 3 -> "03".
func FormatID(id, total int) string {
	return fmt.Sprintf("%0*d", IDWidth(total), id)
}

// IsSelector reports whether arg looks like an ID selector rather than a URL:
// "3", "03", "1-5", "1,3,7", "1-3,8", "3:2".
func IsSelector(arg string) bool {
	if arg == "" {
		return false
	}
	for _, r := range arg {
		if !(r >= '0' && r <= '9') && r != '-' && r != ',' && r != ':' {
			return false
		}
	}
	return true
}

// Selection is one requested group with an optional source number (0 = default).
type Selection struct {
	ID     int
	Source int
}

// ParseSelector expands a selector into selections, keeping order.
// "<id>:<n>" picks source n of a single group; ranges and lists use source 1.
func ParseSelector(arg string) ([]Selection, error) {
	idspec, source := arg, 0
	if i := strings.Index(arg, ":"); i >= 0 {
		idspec = arg[:i]
		n, err := strconv.Atoi(arg[i+1:])
		if err != nil || n < 1 {
			return nil, fmt.Errorf("invalid source number in %q", arg)
		}
		source = n
		if strings.ContainsAny(idspec, "-,") {
			return nil, fmt.Errorf("%q: a source can only be chosen for a single ID", arg)
		}
	}

	var out []Selection
	for _, part := range strings.Split(idspec, ",") {
		if part == "" {
			continue
		}
		lo, hi := part, part
		if i := strings.Index(part, "-"); i >= 0 {
			lo, hi = part[:i], part[i+1:]
		}
		a, err1 := strconv.Atoi(lo)
		b, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || a < 1 || b < a {
			return nil, fmt.Errorf("invalid ID or range %q", part)
		}
		if b-a > 1000 {
			return nil, fmt.Errorf("range %q is too large", part)
		}
		for id := a; id <= b; id++ {
			out = append(out, Selection{ID: id, Source: source})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("invalid ID selector %q", arg)
	}
	return out, nil
}

// Get returns the group with the given ID in the current view.
func (s *Search) Get(id int) (*Group, error) {
	if id < 1 || id > len(s.Items) {
		return nil, fmt.Errorf("ID %d not found: the last search has %d results", id, len(s.Items))
	}
	g := s.Items[id-1]
	return &g, nil
}

// Source returns source n (1-based) of the group.
func (g *Group) Source(n int) (*Source, error) {
	if n < 1 || n > len(g.Sources) {
		return nil, fmt.Errorf("source %d not found: %q has %d sources", n, g.Name, len(g.Sources))
	}
	src := g.Sources[n-1]
	return &src, nil
}

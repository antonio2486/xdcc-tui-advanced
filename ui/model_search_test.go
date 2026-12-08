package ui

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"xdcc-cli/results"
	"xdcc-cli/search"
	"xdcc-cli/xdcc"
)

func mustIRCFile(t *testing.T, raw string) xdcc.IRCFile {
	t.Helper()
	u, err := xdcc.ParseURL(raw)
	if err != nil {
		t.Fatalf("ParseURL(%q): %v", raw, err)
	}
	return *u
}

func keyRunes(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func sendKey(m Model, msg tea.KeyMsg) (Model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

func typeText(m Model, s string) (Model, []tea.Cmd) {
	var cmds []tea.Cmd
	for _, r := range s {
		var cmd tea.Cmd
		m, cmd = sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return m, cmds
}

func collectMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, collectMsgs(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func isAppMsg(msg tea.Msg) bool {
	if msg == nil {
		return false
	}
	t := reflect.TypeOf(msg)
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	pkg := t.PkgPath()
	return pkg == "xdcc-cli/ui" || pkg == "xdcc-cli/xdcc"
}

func runAppCmds(m Model, cmd tea.Cmd) Model {
	queue := collectMsgs(cmd)
	for steps := 0; len(queue) > 0 && steps < 16; steps++ {
		msg := queue[0]
		queue = queue[1:]
		if !isAppMsg(msg) {
			continue
		}
		next, nextCmd := m.Update(msg)
		m = next.(Model)
		queue = append(queue, collectMsgs(nextCmd)...)
	}
	return m
}

func hasQuitMsg(cmd tea.Cmd) bool {
	for _, msg := range collectMsgs(cmd) {
		if _, ok := msg.(tea.QuitMsg); ok {
			return true
		}
	}
	return false
}

func extractSearchResultMsg(t *testing.T, cmd tea.Cmd) SearchResultMsg {
	t.Helper()
	for _, msg := range collectMsgs(cmd) {
		if srm, ok := msg.(SearchResultMsg); ok {
			return srm
		}
	}
	t.Fatalf("expected a SearchResultMsg from cmd, got none")
	return SearchResultMsg{}
}

func sampleSearchResult(t *testing.T) *search.Result {
	t.Helper()
	return &search.Result{
		Items: []search.XdccFileInfo{
			{
				URL:      mustIRCFile(t, "irc://irc.example.net/#debian/IsoBotA/12"),
				Name:     "debian-12.5.0-amd64-netinst.iso",
				Size:     628 * search.MegaByte,
				Slot:     12,
				Provider: "xdcc.eu",
			},
			{
				URL:      mustIRCFile(t, "irc://irc.example.net/#debian/IsoBotB/45"),
				Name:     "debian-12.5.0-amd64-netinst.iso",
				Size:     628 * search.MegaByte,
				Slot:     45,
				Provider: "xdcc.rocks",
			},
			{
				URL:      mustIRCFile(t, "irc://irc.other.org/#linux/UbuntuBot/7"),
				Name:     "ubuntu-24.04-desktop-amd64.iso",
				Size:     2 * search.GigaByte,
				Slot:     7,
				Provider: "xdcc.eu",
			},
		},
	}
}

func TestModelStartupAndSearchFieldFocus(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	m := New(Config{
		Search: func(keywords []string) (*search.Result, error) {
			return &search.Result{}, nil
		},
	})

	if got := m.Screen(); got != "search" {
		t.Fatalf("initial Screen() = %q, want %q", got, "search")
	}

	// Typing letters that are shortcuts elsewhere ('q', 'd') must go into the
	// search field and not quit or change screen.
	m, cmds := typeText(m, "qd")
	for _, c := range cmds {
		if hasQuitMsg(c) {
			t.Fatal("typing 'q' in search field must not quit")
		}
	}
	if got := m.Screen(); got != "search" {
		t.Fatalf("Screen() after typing in search field = %q, want %q", got, "search")
	}
}

func TestModelSearchGroupsAndSavesResults(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	resultsPath := filepath.Join(t.TempDir(), "last-search.json")
	var gotKeywords []string
	fakeRes := sampleSearchResult(t)

	m := New(Config{
		ResultsPath: resultsPath,
		Search: func(keywords []string) (*search.Result, error) {
			gotKeywords = append([]string(nil), keywords...)
			return fakeRes, nil
		},
	})

	m, _ = typeText(m, "debian netinst")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	if len(gotKeywords) != 2 || gotKeywords[0] != "debian" || gotKeywords[1] != "netinst" {
		t.Fatalf("Search called with %v, want [debian netinst]", gotKeywords)
	}

	groups := m.Results()
	if len(groups) != 2 {
		t.Fatalf("len(Results()) = %d, want 2 (two bots with same name grouped into one)", len(groups))
	}
	if groups[0].Name != "debian-12.5.0-amd64-netinst.iso" || len(groups[0].Sources) != 2 {
		t.Errorf("groups[0] = %+v, want debian-12.5.0-amd64-netinst.iso with 2 sources", groups[0])
	}
	if groups[1].Name != "ubuntu-24.04-desktop-amd64.iso" || len(groups[1].Sources) != 1 {
		t.Errorf("groups[1] = %+v, want ubuntu-24.04-desktop-amd64.iso with 1 source", groups[1])
	}

	saved, err := results.Load(resultsPath)
	if err != nil {
		t.Fatalf("results.Load(%q): %v", resultsPath, err)
	}
	if saved.Query != "debian netinst" {
		t.Errorf("saved.Query = %q, want %q", saved.Query, "debian netinst")
	}
	if len(saved.Items) != 2 {
		t.Errorf("len(saved.Items) = %d, want 2", len(saved.Items))
	}
}

func TestModelSearchEmptyResultsPathSkipsSave(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	fakeRes := sampleSearchResult(t)
	m := New(Config{
		ResultsPath: "",
		Search: func(keywords []string) (*search.Result, error) {
			return fakeRes, nil
		},
	})

	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	if len(m.Results()) != 2 {
		t.Fatalf("len(Results()) = %d, want 2", len(m.Results()))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected no files written when ResultsPath is empty, found %d", len(entries))
	}
}

func TestModelSearchIgnoresStaleSeq(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	call := 0
	m := New(Config{
		Search: func(keywords []string) (*search.Result, error) {
			call++
			if call == 1 {
				return &search.Result{
					Items: []search.XdccFileInfo{{
						URL:  mustIRCFile(t, "irc://irc.example.net/#a/BotOld/1"),
						Name: "old-result.iso",
						Size: 100 * search.MegaByte,
					}},
				}, nil
			}
			return &search.Result{
				Items: []search.XdccFileInfo{{
					URL:  mustIRCFile(t, "irc://irc.example.net/#b/BotNew/2"),
					Name: "new-result.iso",
					Size: 200 * search.MegaByte,
				}},
			}, nil
		},
	})

	// First search (do not deliver its result yet).
	m, _ = typeText(m, "old")
	m, cmd1 := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	msg1 := extractSearchResultMsg(t, cmd1)

	// Return focus to search field and start a second search.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	m, _ = typeText(m, " new")
	m, cmd2 := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	msg2 := extractSearchResultMsg(t, cmd2)

	if msg2.Seq <= msg1.Seq {
		t.Fatalf("expected increasing Seq: first=%d, second=%d", msg1.Seq, msg2.Seq)
	}

	// Deliver second result first, then stale first result.
	next, _ := m.Update(msg2)
	m = next.(Model)
	next, _ = m.Update(msg1)
	m = next.(Model)

	got := m.Results()
	if len(got) != 1 || got[0].Name != "new-result.iso" {
		t.Fatalf("Results() = %+v, want only [new-result.iso]", got)
	}
}

func TestModelSearchErrorShownAndKeepsPreviousResults(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	call := 0
	fakeRes := sampleSearchResult(t)
	m := New(Config{
		Search: func(keywords []string) (*search.Result, error) {
			call++
			if call == 1 {
				return fakeRes, nil
			}
			return nil, errors.New("provider timeout")
		},
	})

	// Successful first search.
	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)
	if len(m.Results()) != 2 {
		t.Fatalf("expected 2 results after first search, got %d", len(m.Results()))
	}

	// Failing second search.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	m, cmd = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	if len(m.Results()) != 2 {
		t.Errorf("Results() changed after failed search: got %d, want 2", len(m.Results()))
	}
	if view := m.View(); !strings.Contains(view, "provider timeout") {
		t.Errorf("View() does not contain search error %q:\n%s", "provider timeout", view)
	}
}

func TestModelFilterNarrowsAndEscClearsWithoutSaving(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	resultsPath := filepath.Join(t.TempDir(), "last-search.json")
	fakeRes := sampleSearchResult(t)
	m := New(Config{
		ResultsPath: resultsPath,
		Search: func(keywords []string) (*search.Result, error) {
			return fakeRes, nil
		},
	})

	m, _ = typeText(m, "iso")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)
	if len(m.Results()) != 2 {
		t.Fatalf("expected 2 results before filter, got %d", len(m.Results()))
	}

	// Open filter with '/', type multiple keywords in different case and order.
	m, _ = sendKey(m, keyRunes("/"))
	m, _ = typeText(m, "NETINST debian")

	if got := m.Results(); len(got) != 1 || got[0].Name != "debian-12.5.0-amd64-netinst.iso" {
		t.Fatalf("filtered Results() = %+v, want only debian-12.5.0-amd64-netinst.iso", got)
	}

	// Confirm filter with Enter: filter stays active in view, but is not saved.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.Results()) != 1 {
		t.Fatalf("expected filter to remain after Enter, got %d results", len(m.Results()))
	}
	saved, err := results.Load(resultsPath)
	if err != nil {
		t.Fatalf("results.Load: %v", err)
	}
	if len(saved.Items) != 2 || len(saved.Filters) != 0 {
		t.Errorf("saved search was modified by live filter: items=%d filters=%v", len(saved.Items), saved.Filters)
	}

	// Open filter and press Esc to clear it.
	m, _ = sendKey(m, keyRunes("/"))
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.Results()) != 2 {
		t.Fatalf("expected Esc to clear filter and restore 2 results, got %d", len(m.Results()))
	}
}

func TestModelCtrlFReturnsFocusToSearchField(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	fakeRes := sampleSearchResult(t)
	m := New(Config{
		Search: func(keywords []string) (*search.Result, error) {
			return fakeRes, nil
		},
	})

	// Run a search so focus moves to the results table.
	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	// Return focus to search field with ctrl+f; typing 'q' must not quit.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyCtrlF})
	m, cmd = sendKey(m, keyRunes("q"))
	if hasQuitMsg(cmd) {
		t.Fatal("after ctrl+f, typing 'q' should go to search field and not quit")
	}
}

func TestModelSourcesScreenAndBack(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	fakeRes := sampleSearchResult(t)
	m := New(Config{
		Search: func(keywords []string) (*search.Result, error) {
			return fakeRes, nil
		},
	})

	m, _ = typeText(m, "debian")
	m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = runAppCmds(m, cmd)

	// Press Enter on the first result to open its sources.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if got := m.Screen(); got != "sources" {
		t.Fatalf("Screen() = %q, want %q", got, "sources")
	}
	view := m.View()
	for _, want := range []string{"IsoBotA", "IsoBotB"} {
		if !strings.Contains(view, want) {
			t.Errorf("sources View() missing bot %q:\n%s", want, view)
		}
	}

	// Esc goes back to results ("search").
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if got := m.Screen(); got != "search" {
		t.Fatalf("Screen() after Esc = %q, want %q", got, "search")
	}
}

func TestModelQuitKeys(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	fakeRes := sampleSearchResult(t)
	newAfterSearch := func() Model {
		m := New(Config{
			Search: func(keywords []string) (*search.Result, error) {
				return fakeRes, nil
			},
		})
		m, _ = typeText(m, "debian")
		m, cmd := sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
		return runAppCmds(m, cmd)
	}

	// In search field: 'q' does not quit, ctrl+c does quit.
	m0 := New(Config{Search: func(keywords []string) (*search.Result, error) { return &search.Result{}, nil }})
	_, cmdQInField := sendKey(m0, keyRunes("q"))
	if hasQuitMsg(cmdQInField) {
		t.Error("'q' in search field must not quit")
	}
	_, cmdCtrlCInField := sendKey(m0, tea.KeyMsg{Type: tea.KeyCtrlC})
	if !hasQuitMsg(cmdCtrlCInField) {
		t.Error("ctrl+c in search field must quit")
	}

	// On results table with no active downloads: 'q' and ctrl+c both quit.
	_, cmdQ := sendKey(newAfterSearch(), keyRunes("q"))
	if !hasQuitMsg(cmdQ) {
		t.Error("'q' on results table with no downloads must quit")
	}
	_, cmdCtrlC := sendKey(newAfterSearch(), tea.KeyMsg{Type: tea.KeyCtrlC})
	if !hasQuitMsg(cmdCtrlC) {
		t.Error("ctrl+c on results table with no downloads must quit")
	}
}

func TestModelViewEmptyDoesNotPanicAndShowsHelp(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	m := New(Config{
		Search: func(keywords []string) (*search.Result, error) {
			return &search.Result{}, nil
		},
	})

	view := m.View()
	if strings.TrimSpace(view) == "" {
		t.Fatal("View() on empty model returned empty string")
	}
	// Help bar for search screen should mention key hints.
	if !strings.Contains(view, "enter") && !strings.Contains(view, "q") {
		t.Errorf("View() missing help key hints:\n%s", view)
	}
}

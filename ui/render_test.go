package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"xdcc-cli/results"
	"xdcc-cli/search"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func stripANSI(s string) string {
	return ansiRE.ReplaceAllString(s, "")
}

func withColorProfile(t *testing.T, p termenv.Profile) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(p)
	t.Cleanup(func() {
		lipgloss.SetColorProfile(prev)
	})
}

func sampleGroups() []results.Group {
	return []results.Group{
		{
			ID:   1,
			Name: "debian-12.5.0-amd64-netinst.iso",
			Size: 628 * search.MegaByte,
			Sources: []results.Source{
				{N: 1, URL: "irc://irc.example.net/#debian/IsoBotA/12", Size: 628 * search.MegaByte, Provider: "xdcc.eu"},
				{N: 2, URL: "irc://irc.example.net/#debian/IsoBotB/45", Size: 628 * search.MegaByte, Provider: "xdcc.rocks"},
				{N: 3, URL: "irc://irc.other.org/#linux/MirrorBot/7", Size: 628 * search.MegaByte, Provider: "xdcc.eu"},
			},
		},
		{
			ID:           2,
			Name:         "debian-12.4.0-amd64-netinst.iso",
			Size:         628 * search.MegaByte,
			Inconsistent: true,
			Sources: []results.Source{
				{N: 1, URL: "irc://irc.example.net/#debian/IsoBotA/10", Size: 628 * search.MegaByte, Provider: "xdcc.eu"},
				{N: 2, URL: "irc://irc.other.org/#linux/OldBot/3", Size: 600 * search.MegaByte, Provider: "xdcc.rocks"},
			},
		},
		{
			ID:   3,
			Name: "checksums.txt",
			Size: -1,
			Sources: []results.Source{
				{N: 1, URL: "irc://irc.example.net/#debian/HashBot/99", Size: -1, Provider: "xdcc.rocks"},
			},
		},
	}
}

func TestResultsTableAscii(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	out := ResultsTable(sampleGroups())

	if strings.Contains(out, "\x1b[") {
		t.Fatalf("expected no ANSI escape codes in Ascii profile, got:\n%q", out)
	}

	for _, want := range []string{
		"ID", "File Name", "Size", "Sources",
		"01", "debian-12.5.0-amd64-netinst.iso", "628MB", "3",
		"02", "debian-12.4.0-amd64-netinst.iso", "~628MB*", "2",
		"03", "checksums.txt", "--", "1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ResultsTable output missing %q:\n%s", want, out)
		}
	}
}

func TestSourcesTableAscii(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	g := sampleGroups()[0]
	out := SourcesTable(g)

	if strings.Contains(out, "\x1b[") {
		t.Fatalf("expected no ANSI escape codes in Ascii profile, got:\n%q", out)
	}

	for _, want := range []string{
		"#", "Network", "Channel", "Bot", "Pack", "Size", "Engine",
		"1", "irc.example.net", "#debian", "IsoBotA", "12", "628MB", "xdcc.eu",
		"2", "IsoBotB", "45", "xdcc.rocks",
		"3", "irc.other.org", "#linux", "MirrorBot", "7",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("SourcesTable output missing %q:\n%s", want, out)
		}
	}
}

func TestSourcesTableUnknownSize(t *testing.T) {
	withColorProfile(t, termenv.Ascii)

	g := sampleGroups()[2]
	out := SourcesTable(g)

	if strings.Contains(out, "\x1b[") {
		t.Fatalf("expected no ANSI escape codes in Ascii profile, got:\n%q", out)
	}
	for _, want := range []string{"1", "irc.example.net", "#debian", "HashBot", "99", "--", "xdcc.rocks"} {
		if !strings.Contains(out, want) {
			t.Errorf("SourcesTable output missing %q:\n%s", want, out)
		}
	}
}

func TestResultsTableTrueColorMatchesAsciiPlainText(t *testing.T) {
	groups := sampleGroups()

	lipgloss.SetColorProfile(termenv.Ascii)
	plain := ResultsTable(groups)

	withColorProfile(t, termenv.TrueColor)
	colored := ResultsTable(groups)

	if !strings.Contains(colored, "\x1b[") {
		t.Fatalf("expected ANSI escape codes in TrueColor profile, got:\n%q", colored)
	}
	if got := stripANSI(colored); got != plain {
		t.Errorf("stripped TrueColor ResultsTable differs from Ascii output.\ngot:\n%s\nwant:\n%s", got, plain)
	}
}

func TestSourcesTableTrueColorMatchesAsciiPlainText(t *testing.T) {
	g := sampleGroups()[0]

	lipgloss.SetColorProfile(termenv.Ascii)
	plain := SourcesTable(g)

	withColorProfile(t, termenv.TrueColor)
	colored := SourcesTable(g)

	if !strings.Contains(colored, "\x1b[") {
		t.Fatalf("expected ANSI escape codes in TrueColor profile, got:\n%q", colored)
	}
	if got := stripANSI(colored); got != plain {
		t.Errorf("stripped TrueColor SourcesTable differs from Ascii output.\ngot:\n%s\nwant:\n%s", got, plain)
	}
}

// Package theme holds the shared Lip Gloss palette and styles (C-1).
//
// It depends only on lipgloss, so low-level packages such as logx can use it.
// Lip Gloss drops colours by itself when output is not a TTY or NO_COLOR is
// set (C-2).
package theme

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	Accent = lipgloss.AdaptiveColor{Light: "#5A4FCF", Dark: "#9D8CFF"}
	Green  = lipgloss.AdaptiveColor{Light: "#1A7F37", Dark: "#4ADE80"}
	Yellow = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#FACC15"}
	Grey   = lipgloss.AdaptiveColor{Light: "#6E7781", Dark: "#8B949E"}
	Red    = lipgloss.AdaptiveColor{Light: "#CF222E", Dark: "#F87171"}
	Border = lipgloss.AdaptiveColor{Light: "#D0D7DE", Dark: "#3B4048"}
)

var (
	AccentText = lipgloss.NewStyle().Foreground(Accent)
	Header     = lipgloss.NewStyle().Bold(true)
	Dim        = lipgloss.NewStyle().Foreground(Grey)
	Good       = lipgloss.NewStyle().Foreground(Green)
	Warn       = lipgloss.NewStyle().Foreground(Yellow)
	Bad        = lipgloss.NewStyle().Foreground(Red).Bold(true)
)

// SourcesStyle colours a source count: 1 grey, 2 yellow, 3+ green.
func SourcesStyle(n int) lipgloss.Style {
	switch {
	case n >= 3:
		return Good
	case n == 2:
		return Warn
	default:
		return Dim
	}
}

// keywords coloured in log lines on screen (C-4), longest first.
var keywords = []struct {
	word  string
	style lipgloss.Style
}{
	{"ALREADY DOWNLOADED", Good},
	{"INTERRUPTED", Warn},
	{"COMPLETED", Good},
	{"STOPPED", Warn},
	{"WARNING", Warn},
	{"ERROR", Bad},
}

// HighlightLog colours the first status keyword found in a log line.
func HighlightLog(line string) string {
	for _, k := range keywords {
		if i := strings.Index(line, k.word); i >= 0 {
			return line[:i] + k.style.Render(k.word) + line[i+len(k.word):]
		}
	}
	return line
}

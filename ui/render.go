package ui

import (
	"strconv"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"

	"xdcc-cli/results"
	"xdcc-cli/search"
	"xdcc-cli/ui/theme"
	"xdcc-cli/xdcc"
)

// FormatSize formats a byte count as the CLI does: 628MB, 1.5GB, "--" if unknown.
func FormatSize(size int64) string {
	if size < 0 {
		return "--"
	}
	f := func(v float64) string {
		if v-float64(int64(v)) > 0 {
			return strconv.FormatFloat(v, 'f', 2, 32)
		}
		return strconv.FormatFloat(v, 'f', 0, 32)
	}
	switch {
	case size >= search.GigaByte:
		return f(float64(size)/float64(search.GigaByte)) + "GB"
	case size >= search.MegaByte:
		return f(float64(size)/float64(search.MegaByte)) + "MB"
	case size >= search.KiloByte:
		return f(float64(size)/float64(search.KiloByte)) + "KB"
	}
	return f(float64(size)) + "B"
}

// GroupSize is the size column of a group: "~628MB*" when sources disagree.
func GroupSize(g *results.Group) string {
	if g.Inconsistent {
		return "~" + FormatSize(g.Size) + "*"
	}
	return FormatSize(g.Size)
}

func newTable(headers ...string) *table.Table {
	return table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(lipgloss.NewStyle().Foreground(theme.Border)).
		Headers(headers...)
}

var cell = lipgloss.NewStyle().Padding(0, 1)

// ResultsTable renders ID | File Name | Size | Sources (C-3).
func ResultsTable(items []results.Group) string {
	t := newTable("ID", "File Name", "Size", "Sources")
	for i := range items {
		g := &items[i]
		t.Row(results.FormatID(g.ID, len(items)), g.Name, GroupSize(g), strconv.Itoa(len(g.Sources)))
	}
	t.StyleFunc(func(row, col int) lipgloss.Style {
		s := cell
		if row == table.HeaderRow {
			return s.Inherit(theme.Header)
		}
		g := &items[row]
		switch col {
		case 0:
			return s.Inherit(theme.AccentText)
		case 2:
			if g.Inconsistent {
				return s.Inherit(theme.Warn)
			}
		case 3:
			return s.Inherit(theme.SourcesStyle(len(g.Sources))).Align(lipgloss.Right)
		}
		return s
	})
	return t.Render()
}

// SourcesTable renders # | Network | Channel | Bot | Pack | Size | Engine.
func SourcesTable(g results.Group) string {
	t := newTable("#", "Network", "Channel", "Bot", "Pack", "Size", "Engine")
	for _, s := range g.Sources {
		row := []string{strconv.Itoa(s.N), s.URL, "", "", "", FormatSize(s.Size), s.Provider}
		if u, err := xdcc.ParseURL(s.URL); err == nil {
			row = []string{strconv.Itoa(s.N), u.Network, u.Channel, u.UserName, strconv.Itoa(u.Slot), FormatSize(s.Size), s.Provider}
		}
		t.Row(row...)
	}
	t.StyleFunc(func(row, col int) lipgloss.Style {
		s := cell
		switch {
		case row == table.HeaderRow:
			return s.Inherit(theme.Header)
		case col == 0 || col == 3:
			return s.Inherit(theme.AccentText)
		case col == 6:
			return s.Inherit(theme.Dim)
		}
		return s
	})
	return t.Render()
}

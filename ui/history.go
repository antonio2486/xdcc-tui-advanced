package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"xdcc-cli/history"
	"xdcc-cli/ui/theme"
	"xdcc-cli/xdcc"
)

// History returns the completed downloads, newest first.
func (m Model) History() []history.Entry {
	out := make([]history.Entry, 0, len(m.hist))
	for i := len(m.hist) - 1; i >= 0; i-- {
		out = append(out, m.hist[i])
	}
	return out
}

// recordCompleted adds a completed row to the history (memory and file).
func (m *Model) recordCompleted(row *download) {
	e := history.Entry{
		Name: row.group.Name, Size: row.size, Dir: row.outDir, CompletedAt: time.Now(),
		Duration: row.recvDur.Round(time.Second), Network: row.network, Bot: row.bot,
	}
	if u, err := xdcc.ParseURL(row.url); err == nil {
		e.Channel = u.Channel
	}
	if row.recvDur > 0 {
		e.AvgBps = float64(row.got) / row.recvDur.Seconds()
	}
	m.hist = append(m.hist, e)
	if m.cfg.HistoryPath != "" {
		if err := history.Append(m.cfg.HistoryPath, e); err != nil {
			m.setStatus("cannot save the history: "+err.Error(), true)
			return
		}
	}
	m.setStatus(fmt.Sprintf("completed %s: see the history (h)", row.group.Name), false)
}

func (m Model) onHistoryKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	n := len(m.hist)
	switch k.String() {
	case "up", "k":
		if m.histCursor > 0 {
			m.histCursor--
		}
	case "down", "j":
		if m.histCursor < n-1 {
			m.histCursor++
		}
	case "esc", "h":
		m.screen = m.histBack
	}
	return m, nil
}

func (m Model) openHistory() Model {
	if m.screen != screenHistory {
		m.histBack = m.screen
		if m.histBack == screenSources {
			m.histBack = screenMain
		}
	}
	m.screen = screenHistory
	m.histCursor = 0
	return m
}

func formatDuration(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	d = d.Round(time.Second)
	h, mm, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, mm, s)
	}
	if mm > 0 {
		return fmt.Sprintf("%dm%02ds", mm, s)
	}
	return fmt.Sprintf("%ds", s)
}

func (m Model) historyView(w int) string {
	var b strings.Builder
	b.WriteString("\n" + theme.Header.Render("History of completed downloads") + "\n\n")
	list := m.History()
	if len(list) == 0 {
		b.WriteString(theme.Dim.Render("No completed downloads yet.") + "\n")
		return b.String()
	}
	nameW := max(20, w-78)
	header := fmt.Sprintf("  %-16s %-*s %9s %10s %11s  %s", "Completed", nameW, "File", "Size", "Time", "Avg speed", "Source")
	b.WriteString(theme.Header.Render(header) + "\n")
	start, end := window(m.histCursor, len(list), max(5, m.height-12))
	for i := start; i < end; i++ {
		e := list[i]
		marker := "  "
		name := fmt.Sprintf("%-*s", nameW, truncate(e.Name, nameW))
		if i == m.histCursor {
			marker = theme.AccentText.Render("▶ ")
			name = theme.Header.Render(name)
		}
		speed := "-"
		if e.AvgBps > 0 {
			speed = xdcc.FormatSize(int64(e.AvgBps)) + "/s"
		}
		src := e.Network + " " + e.Bot
		b.WriteString(fmt.Sprintf("%s%s %s %9s %10s %11s  %s\n", marker, theme.Dim.Render(e.CompletedAt.Local().Format("2006-01-02 15:04")),
			name, xdcc.FormatSize(e.Size), formatDuration(e.Duration), speed, theme.Dim.Render(truncate(src, 40))))
	}
	if len(list) > end-start {
		b.WriteString(theme.Dim.Render(fmt.Sprintf("  %d-%d of %d", start+1, end, len(list))) + "\n")
	}
	if e := list[m.histCursor]; e.Dir != "" {
		b.WriteString("\n" + theme.Dim.Render("saved in "+filepath.Join(e.Dir, e.Name)) + "\n")
	}
	return b.String()
}

// deletePartial removes the partial data of an interrupted or failed row
// from disk and drops the row.
func (m Model) deletePartial(row *download) Model {
	dir := row.outDir
	if dir == "" {
		dir = m.cfg.OutDir
	}
	p := &xdcc.PartFile{Dir: dir, Name: xdcc.SafeFileName(row.group.Name)}
	var errs []string
	removed := 0
	for _, f := range []string{p.PartPath(), p.MetaPath(), p.LockPath()} {
		if err := os.Remove(f); err == nil {
			if f == p.PartPath() {
				removed++
			}
		} else if !os.IsNotExist(err) {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		m.setStatus("cannot delete: "+strings.Join(errs, "; "), true)
		return m
	}
	for i, x := range m.dl.items {
		if x == row {
			m.dl.items = append(m.dl.items[:i], m.dl.items[i+1:]...)
			break
		}
	}
	m.dl.cursor = m.dl.nearestVisible(m.dl.cursor)
	if removed > 0 {
		m.setStatus("deleted the partial data of "+row.group.Name, false)
	} else {
		m.setStatus("removed "+row.group.Name+" (no partial file on disk)", false)
	}
	return m
}

func (m Model) deleteConfirmView() string {
	row := m.dl.byID(m.dl.confirmDelete)
	if row == nil {
		return ""
	}
	return theme.Warn.Render(fmt.Sprintf("Delete %s (%s downloaded) from disk? This cannot be undone. ",
		row.group.Name, xdcc.FormatSize(row.pos))) +
		theme.AccentText.Render("y") + theme.Dim.Render("/") + theme.AccentText.Render("n")
}

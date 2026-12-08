package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"xdcc-cli/config"
	"xdcc-cli/results"
	"xdcc-cli/ui/theme"
	"xdcc-cli/xdcc"
)

// dirState is the download directory prompt ('o') and the confirmations
// about directories and free space.
type dirState struct {
	editing bool
	input   textinput.Model
	hint    string // completion candidates

	createDir string // directory waiting for "create it?" confirmation

	spaceGroup *results.Group // download waiting for "not enough space" confirmation
	spaceN     int
	spaceNeed  int64
	spaceFree  int64
	spaceOK    bool // the next startDownload skips the space check
}

func (m *Model) openDirPrompt() {
	in := textinput.New()
	in.Prompt = "download directory: "
	in.Cursor.SetMode(cursor.CursorStatic)
	in.CharLimit = 4096
	in.SetValue(m.cfg.OutDir)
	in.CursorEnd()
	in.Focus()
	m.dir = dirState{editing: true, input: in}
}

func (m Model) onDirKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.Type {
	case tea.KeyEsc:
		m.dir.editing = false
		return m, nil
	case tea.KeyTab:
		out, cands := config.CompleteDir(m.dir.input.Value())
		m.dir.input.SetValue(out)
		m.dir.input.CursorEnd()
		m.dir.hint = ""
		if len(cands) > 1 {
			m.dir.hint = strings.Join(cands, "  ")
		}
		return m, nil
	case tea.KeyEnter:
		p := strings.TrimSpace(m.dir.input.Value())
		if p == "" {
			return m, nil
		}
		p = config.ExpandHome(p)
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		m.dir.editing = false
		if !config.IsDir(p) {
			if _, err := os.Stat(p); err == nil {
				m.setStatus(p+" is not a directory", true)
				return m, nil
			}
			m.dir.createDir = p
			return m, nil
		}
		return m.setOutDir(p), nil
	}
	var cmd tea.Cmd
	m.dir.input, cmd = m.dir.input.Update(k)
	m.dir.hint = ""
	return m, cmd
}

func (m Model) onCreateDirKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := m.dir.createDir
	switch k.String() {
	case "y", "Y":
		m.dir.createDir = ""
		if err := os.MkdirAll(p, 0o755); err != nil {
			m.setStatus("cannot create "+p+": "+err.Error(), true)
			return m, nil
		}
		return m.setOutDir(p), nil
	case "n", "N", "esc":
		m.dir.createDir = ""
		m.setStatus("download directory unchanged", false)
	}
	return m, nil
}

// setOutDir uses p for new downloads and saves it as the default.
func (m Model) setOutDir(p string) Model {
	m.cfg.OutDir = p
	msg := "new downloads go to " + p
	if m.cfg.ConfigPath != "" {
		c, err := config.Load(m.cfg.ConfigPath)
		if err == nil {
			c.DownloadDir = p
			err = config.Save(m.cfg.ConfigPath, c)
		}
		if err != nil {
			m.setStatus(msg+" (not saved: "+err.Error()+")", true)
			return m
		}
		msg += " (saved as default)"
	}
	m.setStatus(msg, false)
	return m
}

// spaceNeeded returns the bytes still to download for g into dir and the
// free space there; ok is false if the free space is unknown.
func spaceNeeded(dir string, g results.Group) (need, free int64, ok bool) {
	free, err := config.FreeSpace(dir)
	if err != nil || g.Size <= 0 {
		return 0, 0, false
	}
	need = g.Size
	if fi, err := os.Stat(filepath.Join(dir, xdcc.SafeFileName(g.Name)) + ".part"); err == nil {
		need -= fi.Size()
	}
	return need, free, true
}

func (m Model) onSpaceKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	g, n := m.dir.spaceGroup, m.dir.spaceN
	switch k.String() {
	case "y", "Y":
		m.dir.spaceGroup = nil
		m.dir.spaceOK = true
		return m.startDownload(*g, n)
	case "n", "N", "esc":
		m.dir.spaceGroup = nil
		m.dl.switchFor = 0
		m.setStatus("download not started", false)
	}
	return m, nil
}

func (m Model) dirLine() string {
	if m.cfg.OutDir == "" {
		return ""
	}
	s := theme.Dim.Render("→ ") + m.cfg.OutDir
	if free, err := config.FreeSpace(m.cfg.OutDir); err == nil {
		s += theme.Dim.Render(fmt.Sprintf("  (%s free)", FormatSize(free)))
	}
	return s
}

func (m Model) dirView() string {
	switch {
	case m.dir.editing:
		s := m.dir.input.View() + "\n" + theme.Dim.Render("tab: complete  enter: confirm  esc: cancel")
		if m.dir.hint != "" {
			s += "\n" + theme.Dim.Render(m.dir.hint)
		}
		return s
	case m.dir.createDir != "":
		return theme.Warn.Render(m.dir.createDir+" does not exist: create it? ") + theme.AccentText.Render("y") + theme.Dim.Render("/") + theme.AccentText.Render("n")
	case m.dir.spaceGroup != nil:
		return theme.Warn.Render(fmt.Sprintf("Not enough space for %s: %s needed, %s free in %s. Start anyway? ",
			m.dir.spaceGroup.Name, FormatSize(m.dir.spaceNeed), FormatSize(m.dir.spaceFree), m.cfg.OutDir)) +
			theme.AccentText.Render("y") + theme.Dim.Render("/") + theme.AccentText.Render("n")
	}
	return ""
}

func (m Model) dirModal() bool {
	return m.dir.editing || m.dir.createDir != "" || m.dir.spaceGroup != nil
}

package ui

import (
	"fmt"
	"regexp"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

var searchAnsiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\][^\x07]*\x07`)

type viewportSearch struct {
	active  bool
	query   string
	lines   []int // matching 0-based line numbers in active viewport
	cursor  int
	content string // cached stripped content of active viewport
}

func (m *Model) openViewportSearch() {
	m.vpSearch = viewportSearch{active: true}
	m.refreshViewportSearch()
}

func (m *Model) refreshViewportSearch() {
	raw := m.activeViewportRawContent()
	clean := searchAnsiRe.ReplaceAllString(raw, "")
	m.vpSearch.content = clean
	q := strings.ToLower(strings.TrimSpace(m.vpSearch.query))
	m.vpSearch.lines = nil
	if q == "" {
		m.vpSearch.cursor = 0
		return
	}
	for i, ln := range strings.Split(clean, "\n") {
		if strings.Contains(strings.ToLower(ln), q) {
			m.vpSearch.lines = append(m.vpSearch.lines, i)
		}
	}
	if len(m.vpSearch.lines) == 0 {
		m.vpSearch.cursor = 0
		return
	}
	if m.vpSearch.cursor >= len(m.vpSearch.lines) {
		m.vpSearch.cursor = 0
	}
	m.jumpViewportSearch()
}

func (m *Model) activeViewportRawContent() string {
	switch m.tab {
	case tabPlan:
		return strings.Join([]string{m.goalDoc, m.plan, m.spec}, "\n")
	case tabDiff:
		return m.diffStat + "\n" + m.diff
	default:
		w := m.contentWidth()
		parts := make([]string, 0, len(m.blocks))
		for _, b := range m.blocks {
			parts = append(parts, b.render(m, w))
		}
		return strings.Join(parts, "\n")
	}
}

func (m *Model) jumpViewportSearch() {
	if len(m.vpSearch.lines) == 0 {
		return
	}
	target := m.vpSearch.lines[m.vpSearch.cursor]
	off := max(0, target-2)
	m.vps[m.tab].SetYOffset(off)
}

func (m *Model) handleViewportSearchKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if !m.vpSearch.active {
		return nil, false
	}
	switch k.String() {
	case "esc", "ctrl+c", "ctrl+f":
		m.vpSearch.active = false
		return nil, true
	case "enter", "down", "ctrl+n":
		if len(m.vpSearch.lines) > 0 {
			m.vpSearch.cursor = (m.vpSearch.cursor + 1) % len(m.vpSearch.lines)
			m.jumpViewportSearch()
		}
		return nil, true
	case "up", "ctrl+p", "shift+enter":
		if len(m.vpSearch.lines) > 0 {
			m.vpSearch.cursor--
			if m.vpSearch.cursor < 0 {
				m.vpSearch.cursor = len(m.vpSearch.lines) - 1
			}
			m.jumpViewportSearch()
		}
		return nil, true
	case "backspace":
		r := []rune(m.vpSearch.query)
		if len(r) > 0 {
			m.vpSearch.query = string(r[:len(r)-1])
			m.refreshViewportSearch()
		}
		return nil, true
	default:
		if k.Type == tea.KeyRunes && len(k.Runes) > 0 {
			m.vpSearch.query += string(k.Runes)
			m.refreshViewportSearch()
		}
		return nil, true
	}
}

func (m *Model) renderViewportSearch(w int) string {
	if !m.vpSearch.active {
		return ""
	}
	status := "ketik kata kunci"
	if strings.TrimSpace(m.vpSearch.query) != "" {
		if len(m.vpSearch.lines) == 0 {
			status = "0 cocok"
		} else {
			status = fmt.Sprintf("%d/%d (baris %d)", m.vpSearch.cursor+1, len(m.vpSearch.lines), m.vpSearch.lines[m.vpSearch.cursor]+1)
		}
	}
	line := sSel.Render("🔍 Cari ["+tabNames[m.tab]+"]: ") + m.vpSearch.query + sAccent.Render("▏") +
		"   " + sDim.Render(status+" · Enter/↓ berikutnya · ↑ sebelumnya · Esc tutup")
	return sPicker.Width(max(10, w)).Render(truncStr(line, max(10, w-4)))
}

package ui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

const atMaxVisible = 7

var smartContextMentions = []string{"diff", "staged", "verify"}

type repoFilesMsg struct {
	files []string
}

type atPopup struct {
	active    bool
	query     string
	lineIdx   int
	startCol  int
	endCol    int
	matches   []string
	cursor    int
	dismissed string
}

func (m *Model) loadRepoFiles() tea.Cmd {
	if m.repoFilesLoading {
		return nil
	}
	m.repoFilesLoading = true
	eng := m.eng
	return func() tea.Msg {
		return repoFilesMsg{files: eng.RepoFiles()}
	}
}

func (m *Model) updateAtPopup() tea.Cmd {
	if m.mode != modePrompt && m.mode != modeRevise {
		m.at.active = false
		return nil
	}
	ok, query, lineIdx, startCol, endCol := findAtToken(m.ta.Value(), m.ta.Line(), currentLineCol(m))
	if !ok {
		m.at.active = false
		m.at.dismissed = ""
		return nil
	}
	tokenKey := m.ta.Value()
	if m.at.dismissed != "" && m.at.dismissed == tokenKey {
		m.at.active = false
		return nil
	}
	m.at.dismissed = ""
	var cmd tea.Cmd
	if m.repoFilesAt.IsZero() || time.Since(m.repoFilesAt) > 15*time.Second {
		cmd = m.loadRepoFiles()
	}
	pool := make([]string, 0, len(smartContextMentions)+len(m.repoFiles))
	pool = append(pool, smartContextMentions...)
	pool = append(pool, m.repoFiles...)
	matches := fuzzyFilterFiles(pool, query, 50)
	if len(matches) == 0 {
		m.at.active = false
		return cmd
	}
	m.at.active = true
	m.at.query = query
	m.at.lineIdx = lineIdx
	m.at.startCol = startCol
	m.at.endCol = endCol
	m.at.matches = matches
	if m.at.cursor >= len(matches) {
		m.at.cursor = 0
	}
	return cmd
}

func currentLineCol(m *Model) int {
	info := m.ta.LineInfo()
	return info.StartColumn + info.ColumnOffset
}

func findAtToken(val string, lineIdx, col int) (ok bool, query string, line int, startCol, endCol int) {
	lines := strings.Split(val, "\n")
	if lineIdx < 0 || lineIdx >= len(lines) {
		return false, "", 0, 0, 0
	}
	runes := []rune(lines[lineIdx])
	if col < 0 {
		col = 0
	}
	if col > len(runes) {
		col = len(runes)
	}
	i := col
	for i > 0 && !unicode.IsSpace(runes[i-1]) {
		i--
	}
	if i >= col || runes[i] != '@' {
		return false, "", 0, 0, 0
	}
	return true, string(runes[i+1 : col]), lineIdx, i, col
}

func (m *Model) acceptAtMatch() {
	if !m.at.active || len(m.at.matches) == 0 {
		return
	}
	chosen := m.at.matches[m.at.cursor]
	lines := strings.Split(m.ta.Value(), "\n")
	if m.at.lineIdx < 0 || m.at.lineIdx >= len(lines) {
		m.at.active = false
		return
	}
	runes := []rune(lines[m.at.lineIdx])
	start := min(m.at.startCol, len(runes))
	end := min(m.at.endCol, len(runes))
	insert := []rune("@" + chosen + " ")
	updated := make([]rune, 0, len(runes)+len(insert))
	updated = append(updated, runes[:start]...)
	updated = append(updated, insert...)
	updated = append(updated, runes[end:]...)
	lines[m.at.lineIdx] = string(updated)
	m.ta.SetValue(strings.Join(lines, "\n"))
	for m.ta.Line() > m.at.lineIdx {
		m.ta.CursorUp()
	}
	m.ta.SetCursor(start + len(insert))
	m.at.active = false
}

func (m *Model) renderAtPopup(w int) string {
	if !m.at.active || len(m.at.matches) == 0 {
		return ""
	}
	total := len(m.at.matches)
	start := 0
	if m.at.cursor >= atMaxVisible {
		start = m.at.cursor - atMaxVisible + 1
	}
	end := min(total, start+atMaxVisible)
	var b strings.Builder
	b.WriteString(sSel.Render("@file / @context"))
	b.WriteString(sDim.Render("  ↑/↓ select · Tab/Enter insert · Esc close"))
	b.WriteByte('\n')
	for i := start; i < end; i++ {
		f := m.at.matches[i]
		truncated := truncStr(f, max(10, w-8))
		if i == m.at.cursor {
			b.WriteString(sSel.Render("❯ @" + truncated))
		} else {
			b.WriteString(sDim.Render("  @" + truncated))
		}
		b.WriteByte('\n')
	}
	if total > atMaxVisible {
		b.WriteString(sFaint.Render(fmt.Sprintf("  … (%d/%d)", m.at.cursor+1, total)))
	}
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

type scoredFile struct {
	path  string
	score int
}

// fuzzyFilterFiles ranks repo paths against query using exact prefix, substring,
// and ordered subsequence matching.
func fuzzyFilterFiles(files []string, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(files) > limit {
			return files[:limit]
		}
		return files
	}
	var scored []scoredFile
	for _, f := range files {
		if sc, ok := fuzzyScore(f, q); ok {
			scored = append(scored, scoredFile{path: f, score: sc})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if len(scored[i].path) != len(scored[j].path) {
			return len(scored[i].path) < len(scored[j].path)
		}
		return scored[i].path < scored[j].path
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]string, len(scored))
	for i, s := range scored {
		out[i] = s.path
	}
	return out
}

func fuzzyScore(path, q string) (int, bool) {
	low := strings.ToLower(path)
	base := strings.ToLower(filepath.Base(path))
	switch {
	case strings.HasPrefix(base, q):
		return 1000 - len(path), true
	case strings.HasPrefix(low, q):
		return 900 - len(path), true
	case strings.Contains(base, q):
		return 800 - len(path), true
	case strings.Contains(low, q):
		return 700 - len(path), true
	}
	// Ordered subsequence match
	qi := 0
	qr := []rune(q)
	score := 400
	prevMatch := -2
	for idx, r := range low {
		if qi < len(qr) && r == qr[qi] {
			if idx == prevMatch+1 {
				score += 15
			}
			if idx == 0 || low[idx-1] == '/' || low[idx-1] == '_' || low[idx-1] == '-' {
				score += 10
			}
			prevMatch = idx
			qi++
		}
	}
	if qi != len(qr) {
		return 0, false
	}
	return score - len(path), true
}

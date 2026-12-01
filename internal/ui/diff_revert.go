package ui

import (
	"fmt"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const revertPopupMaxRows = 8

type revertPopup struct {
	active    bool
	query     string
	matches   []orchestrator.ChangedFile
	cursor    int
	dismissed string
}

func (m *Model) updateRevertPopup() {
	if m.mode != modePrompt || m.at.active || m.histSearch.active || m.slash.active {
		m.revertPop.active = false
		return
	}
	val := m.ta.Value()
	low := strings.ToLower(val)
	if !strings.HasPrefix(low, "/revert ") || strings.Contains(val, "\n") {
		m.revertPop.active = false
		m.revertPop.dismissed = ""
		return
	}
	if m.revertPop.dismissed != "" && m.revertPop.dismissed == val {
		m.revertPop.active = false
		return
	}
	m.revertPop.dismissed = ""

	query := strings.TrimSpace(val[len("/revert "):])
	files := m.eng.ChangedFiles()
	if len(files) == 0 {
		m.revertPop.active = false
		return
	}
	paths := make([]string, len(files))
	byPath := make(map[string]orchestrator.ChangedFile, len(files))
	for i, f := range files {
		paths[i] = f.Path
		byPath[f.Path] = f
	}
	ranked := fuzzyFilterFiles(paths, query, 30)
	if len(ranked) == 0 {
		m.revertPop.active = false
		return
	}
	matches := make([]orchestrator.ChangedFile, 0, len(ranked))
	for _, p := range ranked {
		if cf, ok := byPath[p]; ok {
			matches = append(matches, cf)
		}
	}
	m.revertPop.active = true
	m.revertPop.query = query
	m.revertPop.matches = matches
	if m.revertPop.cursor >= len(matches) {
		m.revertPop.cursor = 0
	}
}

func (m *Model) handleRevertPopupKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if !m.revertPop.active || m.mode != modePrompt {
		return nil, false
	}
	switch k.String() {
	case "up", "ctrl+p":
		if m.revertPop.cursor > 0 {
			m.revertPop.cursor--
		}
		return nil, true
	case "down", "ctrl+n":
		if m.revertPop.cursor < len(m.revertPop.matches)-1 {
			m.revertPop.cursor++
		}
		return nil, true
	case "esc":
		m.revertPop.dismissed = m.ta.Value()
		m.revertPop.active = false
		return nil, true
	case "tab":
		chosen := m.revertPop.matches[m.revertPop.cursor].Path
		m.ta.SetValue("/revert " + chosen)
		m.ta.CursorEnd()
		m.revertPop.active = false
		return nil, true
	case "enter":
		chosen := m.revertPop.matches[m.revertPop.cursor].Path
		m.revertPop.active = false
		m.ta.Reset()
		m.ta.SetHeight(1)
		cmdText := "/revert " + chosen
		m.recordPromptHistory(cmdText)
		return m.runCommand(cmdText), true
	}
	return nil, false
}

func (m *Model) renderRevertPopup(w int) string {
	if !m.revertPop.active || len(m.revertPop.matches) == 0 {
		return ""
	}
	total := len(m.revertPop.matches)
	start := 0
	if m.revertPop.cursor >= revertPopupMaxRows {
		start = m.revertPop.cursor - revertPopupMaxRows + 1
	}
	end := min(total, start+revertPopupMaxRows)

	var b strings.Builder
	b.WriteString(sWarn.Bold(true).Render("↺ Revert changed file"))
	b.WriteString(sDim.Render("  ↑/↓ select · Tab complete · Enter revert · Esc close"))
	b.WriteByte('\n')
	for i := start; i < end; i++ {
		cf := m.revertPop.matches[i]
		badge := fmt.Sprintf("[%-2s]", cf.Status)
		line := "  " + sDim.Render(badge) + " " + cf.Path
		if i == m.revertPop.cursor {
			line = sSel.Render("❯ ") + sWarn.Render(badge) + " " + sSel.Render(cf.Path)
		}
		b.WriteString(truncStr(line, max(12, w-4)))
		b.WriteByte('\n')
	}
	if total > revertPopupMaxRows {
		b.WriteString(sFaint.Render(fmt.Sprintf("  … (%d/%d)", m.revertPop.cursor+1, total)))
	}
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

// handleDiffTabKey handles file navigation and selective revert (`r`/`x` +
// y/n confirmation) when viewing the Diff tab.
func (m *Model) handleDiffTabKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if m.diffConfirmRevert != "" {
		switch strings.ToLower(k.String()) {
		case "y", "enter":
			target := m.diffConfirmRevert
			m.diffConfirmRevert = ""
			src, err := m.eng.RevertFile(target)
			if err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
				return nil, true
			}
			m.addInfo(orchestrator.LSuccess, fmt.Sprintf("↺ Reverted `%s` to %s.", target, src))
			return m.loadDiff(), true
		case "n", "esc", "ctrl+c":
			m.diffConfirmRevert = ""
			return nil, true
		default:
			return nil, true
		}
	}

	if m.tab != tabDiff || m.mode != modePrompt || strings.TrimSpace(m.ta.Value()) != "" ||
		m.slash.active || m.at.active || m.revertPop.active || len(m.diffFiles) == 0 {
		return nil, false
	}

	switch k.String() {
	case "up", "k":
		if m.diffCursor > 0 {
			m.diffCursor--
			m.refreshDiffView()
		}
		return nil, true
	case "down", "j":
		if m.diffCursor < len(m.diffFiles)-1 {
			m.diffCursor++
			m.refreshDiffView()
		}
		return nil, true
	case "r", "x":
		if m.diffCursor >= 0 && m.diffCursor < len(m.diffFiles) {
			m.diffConfirmRevert = m.diffFiles[m.diffCursor].Path
			return nil, true
		}
	}
	return nil, false
}

func (m *Model) renderDiffConfirmBar(w int) string {
	bar := sWarn.Bold(true).Render("↺ Revert ") +
		sBold.Render(m.diffConfirmRevert) +
		sDim.Render(" to snapshot/HEAD?  ") +
		sKey.Render("y") + " Confirm Revert   " +
		sKey.Render("n") + " / " + sKey.Render("Esc") + " Cancel"
	return sApproval.Width(max(10, w)).Render(truncStr(bar, max(1, w-2)))
}

func (m *Model) cmdRevert(rest string) tea.Cmd {
	if m.eng.Busy() {
		m.addInfo(orchestrator.LError, "✗ "+orchestrator.ErrBusy.Error())
		return nil
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		files := m.eng.ChangedFiles()
		if len(files) == 0 {
			m.addInfo(orchestrator.LInfo, "No changed files to revert.")
			return nil
		}
		items := make([]pickItem, 0, len(files))
		for _, f := range files {
			items = append(items, pickItem{
				label: fmt.Sprintf("[%-2s] %s", f.Status, f.Path),
				value: f.Path,
			})
		}
		m.openPicker(&picker{
			title: "↺ Selective Revert (1 file -> snapshot/HEAD)",
			items: items,
			onSelect: func(m *Model, it pickItem) tea.Cmd {
				src, err := m.eng.RevertFile(it.value)
				if err != nil {
					m.addInfo(orchestrator.LError, "✗ "+err.Error())
					return nil
				}
				m.addInfo(orchestrator.LSuccess, fmt.Sprintf("↺ Reverted `%s` to %s.", it.value, src))
				return m.loadDiff()
			},
		})
		return nil
	}
	src, err := m.eng.RevertFile(rest)
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("↺ Reverted `%s` to %s.", rest, src))
	return m.loadDiff()
}

func (m *Model) showStats() {
	sessTele := m.eng.SessionTelemetrySnapshot()
	global := orchestrator.LoadGlobalStats()
	rep := m.eng.SessionEfficiencyReport()
	md := orchestrator.FormatStatsMarkdownWithReport(sessTele, global, m.snap.SessionID, &rep)
	m.add(&block{kind: bkMarkdown, text: md, final: true})
	m.refreshStream(true)
}

// extractFileDiff returns the diff section for relPath from fullDiff, or falls
// back to reading single-file diff / untracked preview from repoRoot.
func extractFileDiff(fullDiff, repoRoot, relPath string) string {
	marker := "diff --git a/" + relPath + " b/" + relPath
	idx := strings.Index(fullDiff, marker)
	if idx >= 0 {
		rest := fullDiff[idx:]
		if next := strings.Index(rest[len(marker):], "\ndiff --git "); next >= 0 {
			return strings.TrimRight(rest[:len(marker)+next], "\n")
		}
		return strings.TrimRight(rest, "\n")
	}
	if repoRoot != "" {
		return orchestrator.GitDiffFile(repoRoot, relPath)
	}
	return ""
}

func renderDiffStatusBadge(st string) string {
	switch st {
	case "A", "??":
		return sOK.UnsetBold().Render(fmt.Sprintf("[%-2s]", st))
	case "D":
		return sFail.UnsetBold().Render(fmt.Sprintf("[%-2s]", st))
	default:
		return sWarn.Render(fmt.Sprintf("[%-2s]", st))
	}
}

func renderDiffLines(sb *strings.Builder, diffText string, w int) {
	for ln := range strings.SplitSeq(diffText, "\n") {
		ln = expandTabs(ln)
		if lipgloss.Width(ln) > w {
			ln = truncStr(ln, w)
		}
		switch {
		case strings.HasPrefix(ln, "diff --git"):
			sb.WriteByte('\n')
			sb.WriteString(sWarn.Bold(true).Render(ln))
		case strings.HasPrefix(ln, "+++"), strings.HasPrefix(ln, "---"), strings.HasPrefix(ln, "index "):
			sb.WriteString(sDim.Render(ln))
		case strings.HasPrefix(ln, "@@"):
			sb.WriteString(sInfo.Render(ln))
		case strings.HasPrefix(ln, "+"):
			sb.WriteString(sOK.UnsetBold().Render(ln))
		case strings.HasPrefix(ln, "-"):
			sb.WriteString(sFail.UnsetBold().Render(ln))
		default:
			sb.WriteString(ln)
		}
		sb.WriteByte('\n')
	}
}

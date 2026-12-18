package ui

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
)

// View implements tea.Model with an omp-style layout:
// clean top strip -> spacious viewport -> docked bordered editor -> bottom powerline footer.
func (m *Model) View() string {
	if !m.ready {
		return "\n  loading orbit…"
	}
	if m.showSplash {
		return m.renderSplash()
	}
	if m.mode == modeCopyPlain && m.copyPlain != nil {
		return m.renderCopyPlain()
	}
	parts := []string{m.renderTopBar()}
	if ps := m.renderPlanStrip(); ps != "" {
		parts = append(parts, ps)
	}
	vpView := m.vps[m.tab].View()
	if _, _, _, _, ok := m.sel.normalized(); ok {
		vpView = highlightViewportSelection(vpView, m.vps[m.tab].YOffset, m.sel)
	}
	parts = append(parts, vpView)
	if as := m.renderAgentStrip(); as != "" {
		parts = append(parts, as)
	}
	if h := m.renderHint(); h != "" {
		parts = append(parts, h)
	}
	parts = append(parts, m.renderInput(), m.renderStatus())
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func (m *Model) viewportTopY() int {
	return m.topBarHeight() + m.planStripHeight()
}

const maxTextareaLines = 10

// layout recomputes component sizes after every update.
func (m *Model) layout() {
	if !m.ready {
		return
	}
	m.ta.SetWidth(max(10, m.width-6))
	visualLines := taVisualLines(m.ta.Value(), m.ta.Width())

	fixedOther := m.topBarHeight() + m.statusBarHeight() +
		m.planStripHeight() + m.agentStripHeight() + m.hintHeight()
	frameOverhead := 2
	if m.textareaRendered() {
		frameOverhead = max(2, lipgloss.Height(m.renderInput())-m.ta.Height())
	}
	const minViewportH = 3
	maxH := clamp(m.height-fixedOther-minViewportH-frameOverhead, 1, maxTextareaLines)
	targetH := clamp(visualLines, 1, maxH)
	prevH := m.ta.Height()
	m.ta.SetHeight(targetH)

	if visualLines <= targetH {
		if m.ta.Value() != "" && (prevH != targetH || m.taLastVisualLines != visualLines) {
			resetTextareaScroll(&m.ta)
		}
	} else if m.ta.Focused() {
		// Ensure textarea viewport scrolls to keep cursor visible after SetHeight/SetValue.
		m.ta, _ = m.ta.Update(nil)
	}
	m.taLastVisualLines = visualLines

	used := fixedOther + m.inputHeight()
	vh := max(minViewportH, m.height-used)
	for i := range m.vps {
		if m.vps[i].Width != m.width || m.vps[i].Height != vh {
			wasAtBottom := m.vps[i].AtBottom() || m.vps[i].TotalLineCount() <= m.vps[i].Height
			m.vps[i].Width = m.width
			m.vps[i].Height = vh
			if i == tabStream && wasAtBottom && !m.sel.active && !m.sel.hasRange {
				m.vps[i].GotoBottom()
			} else if maxOff := max(0, m.vps[i].TotalLineCount()-vh); m.vps[i].YOffset > maxOff {
				m.vps[i].SetYOffset(maxOff)
			}
		}
	}
}

func (m *Model) topBarHeight() int {
	return 2
}

func (m *Model) planStripHeight() int {
	s := m.snap
	if s.PlanTotal <= 0 {
		return 0
	}
	if s.Phase != orchestrator.PhaseCode && s.Phase != orchestrator.PhaseVerify && s.Phase != orchestrator.PhaseReview {
		return 0
	}
	return 1
}

func (m *Model) agentStripHeight() int {
	n := 0
	for _, a := range m.snap.Agents {
		if a.Status == "running" {
			n++
		}
	}
	return n
}

func (m *Model) statusBarHeight() int {
	return 1
}

func (m *Model) hintHeight() int {
	if m.toastText != "" && time.Now().Before(m.toastUntil) {
		return 1
	}
	if m.mode == modePrompt && m.hint != "" && !m.slash.active && !m.at.active && !m.histSearch.active && !m.vpSearch.active {
		return 1
	}
	return 0
}

func (m *Model) inputHeight() int {
	if m.confirmQuit ||
		m.mode == modeApproval ||
		(m.mode == modePicker && m.picker != nil) ||
		(m.mode == modeGoalWizard && m.goalWiz != nil) ||
		(m.mode == modeCommitConfirm && m.commitPlan != nil) ||
		m.mode == modeCommitEdit ||
		m.diffConfirmRevert != "" ||
		m.vpSearch.active ||
		m.histSearch.active ||
		m.revertPop.active ||
		m.slash.active ||
		m.at.active ||
		(m.mode == modePrompt && !m.snap.Busy && m.await == orchestrator.AwaitDiscovery && len(m.discOpts) > 0) {
		return lipgloss.Height(m.renderInput())
	}
	return m.ta.Height() + 2
}

func (m *Model) renderSplash() string {
	w := max(1, m.width)
	h := max(1, m.height)
	var parts []string
	switch {
	case w >= 48 && h >= 18:
		parts = append(parts, strings.Join(renderSplashOrbitLines(m.animFrame), "\n"))
		var wordmark strings.Builder
		for i, ln := range orbitLogoLines {
			if i > 0 {
				wordmark.WriteByte('\n')
			}
			wordmark.WriteString(renderWaveASCIILine(ln, i, m.animFrame))
		}
		parts = append(parts, wordmark.String(), "",
			renderWaveText(orbitBrandMark, m.animFrame)+"  "+sBold.Render("v"+m.version),
			sDim.Render("autonomous coding loop · press any key to skip"),
		)
	case w >= 40 && h >= 10:
		parts = append(parts,
			strings.Join(renderOrbitLogoLines(m.animFrame), "\n"),
			"",
			renderWaveText(orbitBrandMark, m.animFrame)+"  "+sBold.Render("v"+m.version),
			sDim.Render("autonomous coding loop · press any key to skip"),
		)
	case w >= 32 && h >= 10:
		parts = append(parts,
			strings.Join(renderOrbitGrid(bannerOrbitGrid, bannerOrbitPath, m.animFrame), "\n"),
			"",
			renderWaveText(orbitBrandMark, m.animFrame)+"  "+sBold.Render("v"+m.version),
			sDim.Render("press any key to skip"),
		)
	default:
		parts = append(parts, renderWaveText(orbitBrandMark, m.animFrame)+" "+sDim.Render("v"+m.version))
	}
	content := lipgloss.JoinVertical(lipgloss.Center, parts...)
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, content)
}

func (m *Model) renderTopBar() string {
	w := max(1, m.width)
	var ph []string
	for _, p := range orchestrator.Phases {
		if p == m.snap.Phase {
			ph = append(ph, sPhaseOn.Render(string(p)))
		} else {
			ph = append(ph, sPhaseOff.Render(string(p)))
		}
	}
	left := " " + renderWaveText(orbitBrandMark, m.animFrame) + sFaint.Render(" │ ") + strings.Join(ph, sFaint.Render(" · "))
	if m.snap.SessionName != "" {
		left += sFaint.Render(" · ") + sWarn.Render(truncStr(m.snap.SessionName, 20))
	}
	if m.snap.GoalObjective != "" {
		left += sFaint.Render(" · ") + sOK.UnsetBold().Render("🎯 "+truncStr(m.snap.GoalObjective, 26))
	}

	var tabs []string
	for i, name := range tabNames {
		lbl := name
		if i == tabPlan && (m.plan != "" || m.spec != "" || m.goalDoc != "") {
			lbl += " ●"
		}
		if i == m.tab {
			tabs = append(tabs, sTabOn.Render(lbl))
		} else {
			tabs = append(tabs, sTabOff.Render(lbl))
		}
	}
	right := strings.Join(tabs, " ") + " "

	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	var topLine string
	if gap >= 1 {
		topLine = left + strings.Repeat(" ", gap) + right
	} else {
		topLine = truncStr(left+"  "+right, w)
	}
	hairline := sFaint.Render(strings.Repeat("─", w))
	return topLine + "\n" + hairline
}

func (m *Model) renderPlanStrip() string {
	s := m.snap
	if s.PlanTotal <= 0 {
		return ""
	}
	if s.Phase != orchestrator.PhaseCode && s.Phase != orchestrator.PhaseVerify && s.Phase != orchestrator.PhaseReview {
		return ""
	}
	line := fmt.Sprintf("  ◆ Plan: %d/%d", s.PlanDone, s.PlanTotal)
	if s.PlanCurrent != "" {
		line += " • " + s.PlanCurrent
	}
	return sInfo.Render(truncStr(line, max(10, m.width-2)))
}

// renderAgentStrip renders a compact live panel right above the editor showing
// every currently running agent/subagent, its exact model, current tool, and
// elapsed duration (matching and exceeding omp's subagent visibility).
func (m *Model) renderAgentStrip() string {
	var running []orchestrator.AgentActivity
	for _, a := range m.snap.Agents {
		if a.Status == "running" {
			running = append(running, a)
		}
	}
	if len(running) == 0 {
		return ""
	}
	w := max(10, m.width-2)
	var lines []string
	for _, a := range running {
		icon := "◆"
		nameSt := sInfo
		if a.IsSubagent {
			icon = "🤖"
			nameSt = sAccent
		}
		elapsed := fmtDur(time.Since(a.StartedAt))
		row := fmt.Sprintf("  %s %s %s %s %s",
			icon,
			sInfo.Render(m.spin.View()),
			nameSt.Render(a.Name),
			sFaint.Render("·"),
			sBold.Render(a.Model))
		if a.CurrentTool != "" {
			row += " " + sWarn.Render("▸ "+a.CurrentTool)
		}
		if a.Task != "" {
			row += " " + sDim.Render("— "+a.Task)
		}
		row += " " + sFaint.Render("("+elapsed+")")
		lines = append(lines, truncStr(row, w))
	}
	return strings.Join(lines, "\n")
}

func modeBadge(mode orchestrator.ExecMode) string {
	switch mode {
	case orchestrator.ModeDirect:
		return sModeDirect.Render("DIRECT")
	case orchestrator.ModeAsk:
		return sModeAsk.Render("ASK")
	default:
		return sModeLoop.Render("LOOP")
	}
}

func modeBorderColor(mode orchestrator.ExecMode, busy, revise bool) lipgloss.AdaptiveColor {
	if busy && !revise {
		return cFaint
	}
	switch mode {
	case orchestrator.ModeDirect:
		return cAccent2
	case orchestrator.ModeAsk:
		return cGreen
	default:
		return cAccent
	}
}

// renderStatus renders the omp-style powerline footer docked at the bottom edge.
func (m *Model) renderStatus() string {
	s := m.snap
	sep := sBarSep.Render(" ❯ ")
	var state string
	if s.Busy {
		state = sBar.Foreground(cAccent2).Render(m.spin.View() + " " + s.Job)
	} else {
		col := cDim
		switch s.Status {
		case orchestrator.StatusSuccess:
			col = cGreen
		case orchestrator.StatusPaused, orchestrator.StatusInterrupted, orchestrator.StatusMaxIter:
			col = cYellow
		case orchestrator.StatusAwaitApprov, orchestrator.StatusDiscovery:
			col = cAccent2
		}
		state = sBar.Foreground(col).Render("● " + s.Status)
	}
	model := s.Model
	if model == "" {
		model = s.Heavy
	}
	branch := m.repo.Branch
	if branch == "" {
		branch = "-"
	}

	provName := s.Provider
	if provName == "" {
		provName = m.eng.ProviderName()
	}
	modelLabel := "◆ " + provName + ":" + model
	if s.Busy && s.ActiveRole != "" {
		modelLabel = fmt.Sprintf("◆ %s:%s (%s)", provName, model, s.ActiveRole)
	}
	pathLabel := abbreviatePath(m.repo.Cwd, 24)
	gitLabel := sBarDim.Render(" ⎇ " + branch)
	var dirtyParts []string
	if m.repo.Staged > 0 {
		dirtyParts = append(dirtyParts, sBar.Foreground(cGreen).Render(fmt.Sprintf("+%d", m.repo.Staged)))
	}
	if m.repo.Modified > 0 {
		dirtyParts = append(dirtyParts, sBar.Foreground(cYellow).Render(fmt.Sprintf("~%d", m.repo.Modified)))
	}
	if m.repo.Untracked > 0 {
		dirtyParts = append(dirtyParts, sBar.Foreground(cRed).Render(fmt.Sprintf("?%d", m.repo.Untracked)))
	}
	if len(dirtyParts) > 0 {
		gitLabel += sBar.Render(" ") + strings.Join(dirtyParts, sBar.Render(" "))
	}
	if m.repo.IsWorktree {
		wt := m.repo.WorktreeName
		if wt == "" {
			wt = "wt"
		}
		gitLabel += sBar.Foreground(cYellow).Bold(true).Render(" 🌳 wt:" + wt)
	}
	leftSegs := []string{
		state,
		sBar.Foreground(cBlue).Render(modelLabel),
		sBar.Bold(true).Render("📁 "+pathLabel) + gitLabel,
		sBarDim.Render("iter ") + sBar.Render(fmt.Sprintf("%d/%d", s.Iter, s.MaxIter)),
		sBarDim.Render("v:") + verdictStyle(s.Verify).Render(s.Verify) + sBarDim.Render(" r:") + verdictStyle(s.Verdict).Render(s.Verdict),
	}

	var rightSegs []string
	runningSub := 0
	for _, a := range s.Agents {
		if a.Status == "running" && a.IsSubagent {
			runningSub++
		}
	}
	if runningSub > 0 {
		rightSegs = append(rightSegs, sBar.Foreground(cAccent).Bold(true).Render(fmt.Sprintf("🤖 %d sub", runningSub)))
	}
	if m.updateAvailable != "" {
		rightSegs = append(rightSegs, sBar.Foreground(cGreen).Bold(true).Render(fmt.Sprintf("⬆ %s (/update)", m.updateAvailable)))
	}
	if s.PinnedCount > 0 {
		rightSegs = append(rightSegs, sBar.Foreground(cBlue).Render(fmt.Sprintf("📌%d", s.PinnedCount)))
	}
	if s.Caveman != "" && s.Caveman != orchestrator.CavemanOff {
		rightSegs = append(rightSegs, sBar.Foreground(cYellow).Bold(true).Render("🪨 "+s.Caveman))
	}
	if s.Effort != "" && m.eng.ProviderCapabilities().Effort {
		rightSegs = append(rightSegs, sBarDim.Render("effort:"+s.Effort))
	}
	if s.EconomyMode {
		rightSegs = append(rightSegs, sBar.Foreground(cGreen).Bold(true).Render("eco"))
	}
	if s.MemoryBackend == orchestrator.MemoryBackendLocal {
		rightSegs = append(rightSegs, sBar.Foreground(cGreen).Render("🧠 mem"))
	}
	if s.SavedTokens > 0 {
		rightSegs = append(rightSegs, sBar.Foreground(cGreen).Render("rtk -"+humanInt(s.SavedTokens)))
	}
	if s.BashCount > 0 {
		rightSegs = append(rightSegs, sBar.Foreground(cAccent2).Render(fmt.Sprintf("📎%d", s.BashCount)))
	}
	if s.QueueLen > 0 {
		rightSegs = append(rightSegs, sBar.Foreground(cYellow).Bold(true).Render(fmt.Sprintf("queue %d", s.QueueLen)))
	}
	if s.Tokens > 0 {
		rightSegs = append(rightSegs, sBarDim.Render(humanInt(s.Tokens)+" tok"))
	}
	if s.ContextPct > 0 || s.SessionID != "" {
		rightSegs = append(rightSegs, contextMeterStyle(s.ContextPct).Render(fmt.Sprintf("ctx %d%% %s", s.ContextPct, miniContextBar(s.ContextPct))))
	}
	dur := "-"
	if !s.StartedAt.IsZero() {
		dur = fmtDur(time.Since(s.StartedAt))
	}
	rightSegs = append(rightSegs, sBarDim.Render("⏱ "+dur))

	left := sBar.Render(" ") + strings.Join(leftSegs, sep)
	right := strings.Join(rightSegs, sBarSep.Render(" · ")) + sBar.Render(" ")

	w := max(1, m.width)
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap >= 1 {
		return left + sBar.Render(strings.Repeat(" ", gap)) + right
	}
	combined := truncStr(left+sBarSep.Render(" │ ")+right, w)
	pad := max(0, w-lipgloss.Width(combined))
	return combined + sBar.Render(strings.Repeat(" ", pad))
}

func miniContextBar(pct int) string {
	filled := clamp((pct+10)/20, 0, 5)
	return strings.Repeat("▰", filled) + strings.Repeat("▱", 5-filled)
}

func contextMeterStyle(pct int) lipgloss.Style {
	switch {
	case pct > 85:
		return sBar.Foreground(cRed).Bold(true)
	case pct >= 60:
		return sBar.Foreground(cYellow).Bold(true)
	default:
		return sBar.Foreground(cGreen)
	}
}

func verdictStyle(v string) lipgloss.Style {
	switch v {
	case "PASS", orchestrator.VerdictApprove:
		return sBar.Foreground(cGreen).Bold(true)
	case "FAIL", orchestrator.VerdictRequestChanges, orchestrator.VerdictUnknown:
		return sBar.Foreground(cRed).Bold(true)
	case "SKIP":
		return sBar.Foreground(cYellow)
	}
	return sBarDim
}

func (m *Model) renderHint() string {
	if m.toastText != "" && time.Now().Before(m.toastUntil) {
		return " " + sOK.Render(truncStr("✓ "+m.toastText, max(10, m.width-2)))
	}
	if m.mode == modePrompt && m.hint != "" && !m.slash.active && !m.at.active && !m.histSearch.active && !m.vpSearch.active {
		return " " + sDim.Render(truncStr("💡 "+m.hint, max(10, m.width-2)))
	}
	return ""
}

func (m *Model) renderInput() string {
	w := max(10, m.width-2)
	if m.confirmQuit {
		bar := sWarn.Bold(true).Render("⚠ Are you sure you want to quit orbit?  ") +
			sKey.Render("y") + " / " + sKey.Render("Ctrl+C") + " Quit   " +
			sKey.Render("n") + " / " + sKey.Render("Esc") + " Cancel"
		if m.snap.SessionID != "" {
			bar += sDim.Render("   (session saved automatically)")
		}
		return sApproval.Width(w).Render(truncStr(bar, max(1, w-2)))
	}
	switch m.mode {
	case modeApproval:
		bar := sWarn.Bold(true).Render("PLAN ready ✦ ") +
			sKey.Render("y") + " Approve & Start Auto-Loop   " +
			sKey.Render("r") + " Revise Plan   " +
			sKey.Render("c") + " Cancel to Idle   " +
			sKey.Render("Ctrl+G") + " $EDITOR" +
			sDim.Render("   (Tab → view PLAN)")
		return sApproval.Width(w).Render(truncStr(bar, max(1, w-2)))
	case modePicker:
		if m.picker != nil {
			return m.picker.view(w)
		}
	case modeGoalWizard:
		if m.goalWiz != nil {
			return m.renderGoalWizard(w)
		}
	case modeCommitConfirm:
		if m.commitPlan != nil {
			return m.renderCommitConfirmModal(w)
		}
	case modeCommitEdit:
		hdr := sApproval.Width(w).Render(sWarn.Bold(true).Render("✎ Edit Commit Message") + "   " + sKey.Render("Enter") + " Save   " + sKey.Render("Esc") + " Back")
		return hdr + "\n" + m.renderOMPEditorBox(max(10, m.width))
	}

	if m.diffConfirmRevert != "" {
		return m.renderDiffConfirmBar(w)
	}
	inputView := m.renderOMPEditorBox(max(10, m.width))
	if m.vpSearch.active {
		if vs := m.renderViewportSearch(w); vs != "" {
			return vs + "\n" + inputView
		}
	}
	if m.histSearch.active {
		if hs := m.renderHistorySearch(w); hs != "" {
			return hs + "\n" + inputView
		}
	}
	if m.revertPop.active {
		if rp := m.renderRevertPopup(w); rp != "" {
			return rp + "\n" + inputView
		}
	}
	if m.slash.active {
		if sp := m.renderSlashPopup(w); sp != "" {
			return sp + "\n" + inputView
		}
	}
	if m.at.active {
		if popup := m.renderAtPopup(w); popup != "" {
			return popup + "\n" + inputView
		}
	}
	if m.mode == modePrompt && !m.snap.Busy && m.await == orchestrator.AwaitDiscovery && len(m.discOpts) > 0 {
		if dw := m.renderDiscoveryWidget(w); dw != "" {
			return dw + "\n" + inputView
		}
	}
	return inputView
}

// renderOMPEditorBox draws an omp-style rounded editor box with the active mode
// pill integrated into the top border and subtle key hints in the bottom border.
func (m *Model) renderOMPEditorBox(totalW int) string {
	bCol := modeBorderColor(m.snap.ExecMode, m.snap.Busy, m.mode == modeRevise)
	bStyle := lipgloss.NewStyle().Foreground(bCol)
	innerW := max(4, totalW-4)

	topLeft := bStyle.Render("╭─ ") + modeBadge(m.snap.ExecMode)
	if m.mode == modeRevise {
		topLeft += bStyle.Render(" ") + sWarn.Render("REVISE PLAN")
	} else if m.snap.Busy {
		lbl := m.snap.Job
		if m.snap.ActiveRole != "" {
			lbl = m.snap.ActiveRole + " · " + m.snap.Model
		}
		if !m.snap.StartedAt.IsZero() {
			lbl += " · " + fmtDur(time.Since(m.snap.StartedAt))
		}
		topLeft += bStyle.Render(" ") + sInfo.Render(m.spin.View()+" "+lbl)
	}
	topLeft += bStyle.Render(" ")
	vpScrolled := !m.vps[m.tab].AtBottom() && m.vps[m.tab].TotalLineCount() > m.vps[m.tab].Height
	visualLines := taVisualLines(m.ta.Value(), m.ta.Width())
	taScrolled := visualLines > m.ta.Height()
	curVisual := taCursorVisualLine(m.ta)

	topRight := bStyle.Render("─╮")
	if vpScrolled {
		topRight = sWarn.Render(" ↓ scrolled · Ctrl+End ") + bStyle.Render("─╮")
	} else if taScrolled {
		scrollTag := sInfo.Render(fmt.Sprintf(" ↕ %d/%d ", curVisual, visualLines))
		if m.mode == modePrompt && totalW >= 60 {
			scrollTag += sDim.Render("· Ctrl+J newline ")
		}
		topRight = scrollTag + bStyle.Render("─╮")
	} else if m.mode == modePrompt && m.ta.Value() != "" {
		topRight = sDim.Render(` Ctrl+J / \+Enter newline `) + bStyle.Render("─╮")
	}
	topFill := max(0, totalW-lipgloss.Width(topLeft)-lipgloss.Width(topRight))
	topLine := topLeft + bStyle.Render(strings.Repeat("─", topFill)) + topRight

	taLines := strings.Split(m.ta.View(), "\n")
	var mid []string
	for _, ln := range taLines {
		padded := ln
		if lw := lipgloss.Width(padded); lw < innerW {
			padded += strings.Repeat(" ", innerW-lw)
		} else if lw > innerW {
			padded = truncStr(padded, innerW)
		}
		mid = append(mid, bStyle.Render("│ ")+padded+bStyle.Render(" │"))
	}

	toolHint := "Ctrl+O detail"
	if m.expandTools {
		toolHint = "Ctrl+O collapse"
	}
	botHint := sDim.Render("Shift+Tab mode · / cmd · @ ctx · ! bash · F5 retry · Ctrl+F search · " + toolHint)
	if m.snap.Busy {
		botHint = sDim.Render("Enter queue · Alt+S steer · Ctrl+C stop · " + toolHint)
	}
	botRight := bStyle.Render("─╯")
	if taScrolled && vpScrolled {
		botRight = sInfo.Render(fmt.Sprintf(" ↕ %d/%d ", curVisual, visualLines)) + bStyle.Render("─╯")
	}
	botLeft := bStyle.Render("╰─ ") + truncStr(botHint, max(4, totalW-8-lipgloss.Width(botRight))) + bStyle.Render(" ")
	botFill := max(0, totalW-lipgloss.Width(botLeft)-lipgloss.Width(botRight))
	botLine := botLeft + bStyle.Render(strings.Repeat("─", botFill)) + botRight

	return topLine + "\n" + strings.Join(mid, "\n") + "\n" + botLine
}

// renderBanner renders an omp-style 2-column centered Welcome Card (collapsing
// gracefully on narrow terminals).
func (m *Model) renderBanner(w int) string {
	cfg := m.eng.Config()
	plan := m.eng.VerifyPlan()
	provName := m.eng.ProviderName()
	caps := m.eng.ProviderCapabilities()
	bin, err := m.eng.ProviderBinary()
	agentStatus := sOK.Render("✓ ") + sDim.Render(bin)
	if err != nil {
		agentStatus = sFail.Render("✗ " + err.Error())
	}
	var vs []string
	for _, s := range plan.Steps {
		vs = append(vs, s.Name)
	}
	verify := strings.Join(vs, " → ")
	if verify == "" {
		verify = sWarn.Render("none (ORBIT_VERIFY)")
	}
	branch := m.repo.Branch
	if branch == "" {
		branch = "non-git"
	}

	// Left column: gradient brand logo + runtime environment + resumable sessions.
	var left strings.Builder
	if w >= 86 {
		for _, ll := range renderOrbitLogoLines(m.animFrame) {
			left.WriteString(ll)
			left.WriteByte('\n')
		}
		fmt.Fprintf(&left, "  %s  %s\n\n", sBold.Render("orbit v"+m.version), sDim.Render("autonomous loop · "+provName))
	} else {
		fmt.Fprintf(&left, "%s %s\n\n", renderWaveText(orbitBrandMark, m.animFrame), sDim.Render("v"+m.version))
	}

	kv := func(b *strings.Builder, k, v string) {
		fmt.Fprintf(b, "%s %s\n", sDim.Render(fmt.Sprintf("%-7s", k)), v)
	}
	branchVal := sInfo.Render("⎇ " + branch)
	if m.repo.IsWorktree {
		branchVal += " " + sWarn.Bold(true).Render("🌳 worktree:"+m.repo.WorktreeName)
	}
	kv(&left, "Dir", sBold.Render(tildify(m.repo.Cwd)))
	kv(&left, "Git", branchVal)
	kv(&left, "Stack", sInfo.Render(plan.StackLabel())+sDim.Render(" · ")+verify)
	kv(&left, "Model", sBold.Render(cfg.HeavyModel)+sDim.Render(" / ")+sDim.Render(cfg.FastModel))
	loopInfo := fmt.Sprintf("MAX_ITER %d", cfg.MaxIter)
	if caps.Mode && cfg.CoderMode != "" {
		loopInfo += " · mode " + cfg.CoderMode
	}
	kv(&left, "Loop", loopInfo)
	kv(&left, "Agent", sBold.Render(provName)+sDim.Render(" · ")+agentStatus)

	if n := len(m.eng.Sessions()); n > 0 {
		left.WriteByte('\n')
		left.WriteString(sWarn.Render(fmt.Sprintf("↻ %d saved sessions — /resume or /tree", n)))
		left.WriteByte('\n')
	}

	// Right column: loaded context + quick commands + hotkeys.
	var right strings.Builder
	fmt.Fprintf(&right, "%s\n", sBold.Render("Context & Extensions"))
	convs := orchestrator.RepoConventionFiles(m.repo)
	if len(convs) > 0 {
		fmt.Fprintf(&right, "%s%s\n", sDim.Render("  Conventions: "), sInfo.Render(strings.Join(convs, ", ")))
	} else {
		fmt.Fprintf(&right, "%s\n", sDim.Render("  Conventions: (no AGENTS.md / CLAUDE.md found)"))
	}
	if cc := m.eng.CustomCommands(); len(cc) > 0 {
		fmt.Fprintf(&right, "%s%s%s\n", sDim.Render("  Commands:    "), sOK.UnsetBold().Render(fmt.Sprintf("%d custom", len(cc))), sDim.Render(" ("+tildify(orchestrator.CommandsDir())+")"))
	}
	if gr := orchestrator.GlobalRuleFiles(); len(gr) > 0 {
		fmt.Fprintf(&right, "%s%s\n", sDim.Render("  Local rules: "), sOK.UnsetBold().Render(fmt.Sprintf("%d auto-loaded", len(gr))))
	}
	if orchestrator.LoadRepoRules(m.repo) != "" {
		fmt.Fprintf(&right, "%s%s\n", sDim.Render("  Repo rules:  "), sOK.UnsetBold().Render("active (/remember)"))
	}

	fmt.Fprintf(&right, "\n%s%s\n", sBold.Render("Quick Commands"), sDim.Render("  (/ popup · /commands)"))
	cmdPairs := [][2]string{
		{"/guided-goal", "/goal"},
		{"/done", "/quick"},
		{"/plan", "/diff"},
		{"/verify", "/compact"},
		{"/rewind", "/fork"},
		{"/tree", "/resume"},
		{"/mcp", "/caveman"},
		{"/remember", "/model"},
		{"/new", "/quit"},
	}
	for _, pair := range cmdPairs {
		fmt.Fprintf(&right, "  %s %s\n",
			sAccent.Render(fmt.Sprintf("%-14s", pair[0])),
			sInfo.Render(pair[1]))
	}
	fmt.Fprintf(&right, "\n%s", sDim.Render("Ctrl+R history · Ctrl+F search · Ctrl+G $EDITOR · Ctrl+O details"))

	cardW := min(max(24, w-2), 116)
	var body string
	if cardW >= 82 {
		leftW := (cardW - 7) / 2
		rightW := cardW - 7 - leftW
		lCol := lipgloss.NewStyle().Width(leftW).Render(strings.TrimRight(left.String(), "\n"))
		rCol := lipgloss.NewStyle().Width(rightW).BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(cFaint).PaddingLeft(2).Render(strings.TrimRight(right.String(), "\n"))
		body = lipgloss.JoinHorizontal(lipgloss.Top, lCol, " ", rCol)
	} else {
		body = strings.TrimRight(left.String(), "\n") + "\n\n" + strings.TrimRight(right.String(), "\n")
	}
	card := sWelcomeCard.Width(cardW).Render(body)
	if pad := (w - lipgloss.Width(card)) / 2; pad > 1 {
		return "\n" + lipgloss.NewStyle().PaddingLeft(pad).Render(card)
	}
	return "\n" + card
}

func abbreviatePath(p string, maxLen int) string {
	t := tildify(p)
	if len([]rune(t)) <= maxLen {
		return t
	}
	parts := strings.Split(t, "/")
	if len(parts) <= 2 {
		return truncStr(t, maxLen)
	}
	// Keep first (~ or root) and last 2 segments, abbreviate middle dirs to 1 char.
	for i := 1; i < len(parts)-2; i++ {
		if r := []rune(parts[i]); len(r) > 1 {
			parts[i] = string(r[:1])
		}
	}
	return truncStr(strings.Join(parts, "/"), maxLen)
}

func tildify(p string) string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" && home != "/" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

func fmtDur(d time.Duration) string {
	d = d.Round(time.Second)
	h := int(d.Hours())
	mnt := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, mnt, s)
	}
	return fmt.Sprintf("%02d:%02d", mnt, s)
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (m *Model) textareaRendered() bool {
	if m.confirmQuit || m.diffConfirmRevert != "" {
		return false
	}
	switch m.mode {
	case modeApproval, modePicker, modeCommitConfirm, modeCopyPlain:
		return false
	case modeGoalWizard:
		return m.goalWiz != nil && m.goalWizardWantsText()
	default:
		return true
	}
}

// wrapRunesCount mirrors bubbles/textarea's word-wrap line counting for a single
// hard line at the given inner text width.
func wrapRunesCount(runes []rune, width int) int {
	if width <= 0 {
		return 1
	}
	lines := [][]rune{{}}
	var word []rune
	row := 0
	spaces := 0

	for _, r := range runes {
		if unicode.IsSpace(r) {
			spaces++
		} else {
			word = append(word, r)
		}

		if spaces > 0 {
			if lipgloss.Width(string(lines[row]))+lipgloss.Width(string(word))+spaces > width {
				row++
				lines = append(lines, []rune{})
			}
			lines[row] = append(lines[row], word...)
			lines[row] = append(lines[row], []rune(strings.Repeat(" ", spaces))...)
			spaces = 0
			word = nil
		} else if len(word) > 0 {
			lastCharLen := lipgloss.Width(string(word[len(word)-1]))
			if lipgloss.Width(string(word))+lastCharLen > width {
				if len(lines[row]) > 0 {
					row++
					lines = append(lines, []rune{})
				}
				lines[row] = append(lines[row], word...)
				word = nil
			}
		}
	}

	if lipgloss.Width(string(lines[row]))+lipgloss.Width(string(word))+spaces >= width {
		return len(lines) + 1
	}
	return len(lines)
}

func taVisualLines(val string, width int) int {
	if val == "" {
		return 1
	}
	hardLines := strings.Split(val, "\n")
	total := 0
	for _, hl := range hardLines {
		total += wrapRunesCount([]rune(hl), width)
	}
	return max(1, total)
}

func taCursorVisualLine(ta textarea.Model) int {
	val := ta.Value()
	if val == "" {
		return 1
	}
	w := ta.Width()
	hardLines := strings.Split(val, "\n")
	curRow := clamp(ta.Line(), 0, len(hardLines)-1)
	line := 0
	for i := 0; i < curRow; i++ {
		line += wrapRunesCount([]rune(hardLines[i]), w)
	}
	line += ta.LineInfo().RowOffset
	return line + 1
}

func resetTextareaScroll(ta *textarea.Model) {
	val := ta.Value()
	if val == "" {
		return
	}
	row := ta.Line()
	info := ta.LineInfo()
	col := info.StartColumn + info.ColumnOffset
	ta.SetValue(val)
	for ta.Line() < row {
		prevRow := ta.Line()
		prevInfo := ta.LineInfo()
		prevCol := prevInfo.StartColumn + prevInfo.ColumnOffset
		ta.CursorDown()
		curInfo := ta.LineInfo()
		if ta.Line() == prevRow && curInfo.StartColumn+curInfo.ColumnOffset == prevCol {
			break
		}
	}
	ta.SetCursor(col)
}

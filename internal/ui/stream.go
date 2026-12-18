package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
)

func (m *Model) handleEngine(msg orchestrator.Msg) tea.Cmd {
	var extraCmd tea.Cmd
	needStreamRefresh := true
	switch e := msg.(type) {
	case orchestrator.StatusMsg:
		prevState := m.lastState
		m.snap = e.Snap
		m.repo = m.eng.Repo()
		nextState := orchestrator.RuntimeState(m.snap)
		m.lastState = nextState
		m.updatePlaceholder()
		m.notifyTransition(prevState, nextState, m.snap)
		extraCmd = tea.SetWindowTitle(FormatTerminalTitle(m.snap, m.repo))
		needStreamRefresh = false
	case orchestrator.PhaseMsg:
		m.finalizeText()
		m.add(&block{kind: bkPhase, text: e.Title, final: true})
	case orchestrator.AgentStartMsg:
		m.finalizeText()
		m.curAgentRole = string(e.Role)
		m.tools = map[int]*block{}
		m.runText = false
		m.stderrN = 0
		note := ""
		if e.Note != "" {
			note = " · " + e.Note
		}
		m.add(&block{kind: bkInfo, level: orchestrator.LDim, text: fmt.Sprintf("◆ %s · %s%s", e.Role, e.Model, note), final: true})
	case orchestrator.AgentEventMsg:
		needStreamRefresh = m.handleAgentEvent(e.Ev)
	case orchestrator.AgentEndMsg:
		m.finalizeText()
		if m.runText {
			m.recordAgentResponse(m.curAgentRole, m.currentLastAgentText())
		}
		parts := []string{fmt.Sprintf("⏱ %s", e.Duration.Round(100*time.Millisecond))}
		if e.Usage != nil {
			parts = append(parts, fmt.Sprintf("%s tok", humanInt(e.Usage.TotalTokens)))
		}
		m.add(&block{kind: bkInfo, level: orchestrator.LDim, text: "  " + strings.Join(parts, " · "), final: true})
	case orchestrator.InfoMsg:
		m.finalizeText()
		m.add(&block{kind: bkInfo, level: e.Level, text: e.Text, final: true})
	case orchestrator.VerifyStartMsg:
		m.finalizeText()
		b := &block{kind: bkVerify, name: e.Step.Name, summary: e.Step.Cmd, state: stRunning}
		m.verify = b
		m.add(b)
	case orchestrator.VerifyLineMsg:
		if m.verify != nil {
			m.verify.lines = append(m.verify.lines, e.Line)
			if len(m.verify.lines) >= 2048 {
				copy(m.verify.lines, m.verify.lines[len(m.verify.lines)-2000:])
				clear(m.verify.lines[2000:])
				m.verify.lines = m.verify.lines[:2000]
			}
			m.verify.invalidate()
		} else {
			needStreamRefresh = false
		}
	case orchestrator.VerifyEndMsg:
		if m.verify != nil {
			if len(m.verify.lines) > 2000 {
				copy(m.verify.lines, m.verify.lines[len(m.verify.lines)-2000:])
				clear(m.verify.lines[2000:])
				m.verify.lines = m.verify.lines[:2000]
			}
			m.verify.state = stOK
			if !e.Result.OK() {
				m.verify.state = stFail
			}
			m.verify.code = e.Result.ExitCode
			m.verify.dur = e.Result.Duration.Seconds()
			m.verify.invalidate()
			m.verify = nil
		} else {
			needStreamRefresh = false
		}
	case orchestrator.MarkdownMsg:
		m.finalizeText()
		m.recordAgentResponse("report", e.Body)
		m.add(&block{kind: bkMarkdown, text: e.Body, final: true, dirty: true})
	case orchestrator.DocsMsg:
		m.goalDoc, m.spec, m.plan = e.Goal, e.Spec, e.Plan
		m.planDirty = true
		m.refreshPlan()
		needStreamRefresh = false
	case orchestrator.AwaitMsg:
		m.await = e.Mode
		m.hint = e.Hint
		m.discCursor = -1
		if e.Mode == orchestrator.AwaitDiscovery {
			m.discOpts = parseDiscoveryOptions(m.currentLastAgentText())
		} else {
			m.discOpts = nil
		}
		switch e.Mode {
		case orchestrator.AwaitApproval:
			if m.mode != modeCopyPlain {
				m.setMode(modeApproval)
			}
		default:
			if m.mode != modePicker && m.mode != modeGoalWizard && m.mode != modeCommitConfirm && m.mode != modeCommitEdit && m.mode != modeCopyPlain {
				m.setMode(modePrompt)
			}
		}
		needStreamRefresh = false
	case orchestrator.ClearMsg:
		m.clearViewportOnly()
		m.goalDoc, m.spec, m.plan, m.hint = "", "", "", ""
		m.discOpts, m.discCursor, m.lastAgentText = nil, -1, ""
		m.lastAgentBuf.Reset()
		m.agentResponses = nil
		m.curAgentRole = ""
		if m.mode == modeCopyPlain {
			extraCmd = m.closeCopyPlain()
		}
		m.planDirty = true
		m.refreshPlan()
	default:
		needStreamRefresh = false
	}
	if needStreamRefresh {
		m.refreshStream(false)
	}
	return extraCmd
}

func (m *Model) clearViewportOnly() {
	m.blocks = []*block{{kind: bkBanner, final: true, dirty: true}}
	m.curText, m.verify = nil, nil
	m.tools = map[int]*block{}
	m.sel = textSelection{}
}

func (m *Model) handleAgentEvent(ev runner.Event) bool {
	switch ev.Kind {
	case runner.KindText:
		if !m.runText {
			m.lastAgentText = ""
			m.lastAgentBuf.Reset()
		} else if m.lastAgentBuf.Len() == 0 && m.lastAgentText != "" {
			m.lastAgentBuf.WriteString(m.lastAgentText)
			m.lastAgentText = ""
		}
		if m.curText == nil {
			m.curText = &block{kind: bkStream}
			m.add(m.curText)
		}
		m.curText.appendText(ev.Text)
		m.curText.invalidate()
		m.lastAgentBuf.WriteString(ev.Text)
		m.runText = true
		return true
	case runner.KindStepDone:
		if m.curText == nil {
			return false
		}
		m.finalizeText()
		return true
	case runner.KindToolStart:
		m.finalizeText()
		b := &block{kind: bkTool, name: ev.Tool.Name, summary: ev.Tool.Summary(), state: stRunning}
		m.tools[ev.StepIndex] = b
		m.add(b)
		return true
	case runner.KindToolEnd:
		m.finalizeText()
		b, ok := m.tools[ev.StepIndex]
		if !ok {
			b = &block{kind: bkTool, name: ev.Tool.Name, summary: ev.Tool.Summary()}
			m.add(b)
		}
		b.state = stOK
		if ev.Tool.Failed {
			b.state = stFail
		}
		if s := ev.Tool.Summary(); s != "" && b.summary == "" {
			b.summary = s
		}
		b.output = ev.Tool.Output
		b.dur = ev.Tool.Duration
		b.invalidate()
		delete(m.tools, ev.StepIndex)
		return true
	case runner.KindResult:
		m.finalizeText()
		hasResp := strings.TrimSpace(ev.Response) != ""
		if ev.Response != "" {
			m.lastAgentText = ev.Response
			m.lastAgentBuf.Reset()
		}
		if !m.runText && hasResp {
			m.add(&block{kind: bkMarkdown, text: ev.Response, final: true, dirty: true})
		}
		if hasResp {
			m.runText = true
		}
		if m.runText {
			m.recordAgentResponse(m.curAgentRole, m.currentLastAgentText())
		}
		if ev.Status != "" && !strings.EqualFold(ev.Status, "SUCCESS") {
			m.addInfo(orchestrator.LWarn, m.eng.ProviderName()+" status: "+ev.Status+" "+ev.ErrorText)
		}
		// any tool still "running" at the end of a turn is considered finished
		for _, b := range m.tools {
			b.state = stOK
			b.invalidate()
		}
		m.tools = map[int]*block{}
		return true
	case runner.KindError:
		m.finalizeText()
		m.addInfo(orchestrator.LError, m.eng.ProviderName()+" error: "+ev.ErrorText)
		return false
	case runner.KindStderr:
		t := strings.TrimSpace(ev.Text)
		low := strings.ToLower(t)
		if m.stderrN < 6 && (strings.HasPrefix(low, "error") || strings.HasPrefix(low, "fatal") || strings.Contains(low, "failed to start")) {
			m.stderrN++
			m.addInfo(orchestrator.LWarn, m.eng.ProviderName()+": "+t)
		}
		return false
	case runner.KindNonJSON:
		if t := strings.TrimSpace(ev.Text); t != "" {
			m.addInfo(orchestrator.LDim, t)
		}
		return false
	}
	return false
}

func (m *Model) toggleToolExpand() {
	m.expandTools = !m.expandTools
	for _, b := range m.blocks {
		if b.kind == bkTool || b.kind == bkVerify {
			b.invalidate()
		}
	}
	m.refreshStream(false)
}

func (m *Model) finalizeText() {
	if m.curText != nil {
		m.curText.text = m.curText.bodyText()
		m.curText.textBuf.Reset()
		m.curText.final = true
		m.curText.invalidate()
		m.curText = nil
	}
	m.flushLastAgentText()
}

func (m *Model) add(b *block) {
	b.dirty = true
	m.blocks = append(m.blocks, b)
	if len(m.blocks) > 4000 {
		m.blocks = append([]*block{m.blocks[0]}, m.blocks[len(m.blocks)-3000:]...)
	}
}

func (m *Model) addInfo(l orchestrator.Level, text string) {
	m.finalizeText()
	m.add(&block{kind: bkInfo, level: l, text: text, final: true})
	m.refreshStream(false)
}

func (m *Model) addUser(text string) {
	m.finalizeText()
	m.add(&block{kind: bkUser, text: text, final: true})
	m.refreshStream(true)
}

func (m *Model) anyRunning() bool {
	if m.snap.Busy {
		return true
	}
	for i := len(m.blocks) - 1; i >= 0 && i >= len(m.blocks)-50; i-- {
		if m.blocks[i].running() {
			return true
		}
	}
	return false
}

// ---- rendering helpers -------------------------------------------------------

func (m *Model) ensureRenderer() {
	w := m.contentWidth()
	if m.md != nil && m.mdW == w {
		return
	}
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle(m.mdStyle), glamour.WithWordWrap(max(10, w-2)), glamour.WithEmoji())
	if err == nil {
		m.md, m.mdW = r, w
	}
	for _, b := range m.blocks {
		b.invalidate()
	}
	m.planDirty = true
}

func (m *Model) contentWidth() int {
	return max(20, m.width-2)
}

func trimRenderedLineSpaces(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, ln := range lines {
		lastNonSpace := 0
		for j := 0; j < len(ln); {
			if ln[j] == '\x1b' {
				if loc := ansiStripRe.FindStringIndex(ln[j:]); loc != nil && loc[0] == 0 {
					j += loc[1]
					continue
				}
			}
			rv, size := utf8.DecodeRuneInString(ln[j:])
			j += size
			if rv != ' ' && rv != '\t' {
				lastNonSpace = j
			}
		}
		if lastNonSpace == 0 {
			lines[i] = ""
			continue
		}
		tail := ln[lastNonSpace:]
		trimmed := ln[:lastNonSpace]
		if strings.Contains(tail, "\x1b[") {
			trimmed += "\x1b[0m"
		}
		lines[i] = trimmed
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderMarkdown(md string, w int) string {
	if m.md == nil || strings.TrimSpace(md) == "" {
		out := lipgloss.NewStyle().Width(max(1, w)).Render(md)
		return trimRenderedLineSpaces(out)
	}
	out, err := m.md.Render(md)
	if err != nil {
		return md
	}
	out = strings.TrimRight(strings.TrimLeft(out, "\n"), "\n ")
	return trimRenderedLineSpaces(out)
}

func (m *Model) setViewportContent(tab int, content string) {
	m.vpContent[tab] = content
	m.vps[tab].SetContent(content)
}

func (m *Model) refreshStream(forceBottom bool) {
	if !m.ready {
		return
	}
	vp := &m.vps[tabStream]
	atBottom := vp.AtBottom() || vp.TotalLineCount() <= vp.Height
	w := m.contentWidth()
	rendered := make([]string, len(m.blocks))
	total := 0
	for i, b := range m.blocks {
		s := b.render(m, w)
		rendered[i] = s
		total += len(s) + 1
	}
	var sb strings.Builder
	if len(rendered) == 0 {
		sb.WriteByte('\n')
	} else {
		sb.Grow(total)
		for _, s := range rendered {
			sb.WriteString(s)
			sb.WriteByte('\n')
		}
	}
	m.setViewportContent(tabStream, sb.String())
	if !m.sel.active && (forceBottom || (atBottom && !m.sel.hasRange)) {
		vp.GotoBottom()
	}
}

func (m *Model) refreshPlan() {
	if !m.ready {
		return
	}
	w := m.contentWidth()
	var sb strings.Builder
	if strings.TrimSpace(m.goalDoc) == "" && strings.TrimSpace(m.spec) == "" && strings.TrimSpace(m.plan) == "" {
		sb.WriteByte('\n')
		sb.WriteString(sDim.Render("  No GOAL.md / SPEC.md / PLAN.md for this session yet.\n  Send a task prompt or run /guided-goal to build a GOAL & PLAN contract."))
		sb.WriteByte('\n')
	} else {
		divider := "\n\n" + sFaint.Render(strings.Repeat("─", w)) + "\n\n"
		wrote := false
		for _, doc := range []string{m.goalDoc, m.plan, m.spec} {
			if strings.TrimSpace(doc) != "" {
				if wrote {
					sb.WriteString(divider)
				}
				sb.WriteString(m.renderMarkdown(doc, w))
				wrote = true
			}
		}
		sb.WriteByte('\n')
	}
	m.setViewportContent(tabPlan, sb.String())
	m.planDirty = false
}

func (m *Model) refreshDiffView() {
	if !m.ready {
		return
	}
	w := m.contentWidth()
	var sb strings.Builder
	sb.WriteString(sAccent.Render("  git diff --stat"))
	sb.WriteString(sDim.Render("  (live · refreshes every 2s)"))
	sb.WriteByte('\n')
	for ln := range strings.SplitSeq(m.diffStat, "\n") {
		sb.WriteString("  ")
		sb.WriteString(sDim.Render(ln))
		sb.WriteByte('\n')
	}

	if len(m.diffFiles) > 0 {
		if m.diffCursor < 0 {
			m.diffCursor = 0
		}
		if m.diffCursor >= len(m.diffFiles) {
			m.diffCursor = len(m.diffFiles) - 1
		}
		sb.WriteByte('\n')
		sb.WriteString(sAccent.Render(fmt.Sprintf("  Changed Files (%d)", len(m.diffFiles))))
		sb.WriteString(sDim.Render("  ↑/↓ or j/k select · r/x revert selected file"))
		sb.WriteByte('\n')
		for i, cf := range m.diffFiles {
			prefix := "    "
			pathStr := cf.Path
			if i == m.diffCursor {
				prefix = "  " + sSel.Render("❯ ")
				pathStr = sSel.Render(cf.Path)
			}
			line := prefix + renderDiffStatusBadge(cf.Status) + " " + pathStr
			sb.WriteString(truncStr(line, max(12, w)))
			sb.WriteByte('\n')
		}

		sel := m.diffFiles[m.diffCursor]
		sb.WriteByte('\n')
		sb.WriteString(sFaint.Render("  ─── " + sel.Path + " ───"))
		sb.WriteByte('\n')
		fileDiff := extractFileDiff(m.diff, m.repo.Root, sel.Path)
		if strings.TrimSpace(fileDiff) != "" {
			renderDiffLines(&sb, fileDiff, w)
		} else {
			sb.WriteString(sDim.Render("  (binary or empty diff for " + sel.Path + ")"))
			sb.WriteByte('\n')
		}
	} else {
		sb.WriteByte('\n')
		if strings.TrimSpace(m.diff) == "" {
			sb.WriteString(sDim.Render("  (no diff against HEAD)"))
		} else {
			renderDiffLines(&sb, m.diff, w)
		}
	}
	vp := &m.vps[tabDiff]
	off := vp.YOffset
	m.setViewportContent(tabDiff, sb.String())
	vp.SetYOffset(off)
}

func humanInt(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

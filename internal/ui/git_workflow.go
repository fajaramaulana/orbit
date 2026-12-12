package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *Model) cmdReview(rest string) tea.Cmd {
	if m.eng.Busy() || m.commitPreparing {
		m.addInfo(orchestrator.LError, "✗ "+orchestrator.ErrBusy.Error())
		return nil
	}
	target, err := orchestrator.ParseReviewArgs(strings.Fields(rest))
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	label := "/review"
	if t := strings.TrimSpace(rest); t != "" {
		label += " " + t
	}
	m.addUser(label)
	if err := m.eng.StartReview(target); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	return m.switchTab(tabStream)
}

func (m *Model) cmdCommit(rest string) tea.Cmd {
	if m.eng.Busy() || m.commitPreparing {
		m.addInfo(orchestrator.LError, "✗ "+orchestrator.ErrBusy.Error())
		return nil
	}
	opts, err := orchestrator.ParseCommitArgs(splitCommandArgs(rest))
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	ctx, cancel := context.WithCancel(m.eng.Context())
	m.commitPreparing = true
	m.commitCancel = cancel
	m.addInfo(orchestrator.LDim, "⏳ Preparing selective commit plan…")
	return tea.Batch(m.switchTab(tabStream), m.prepareCommitCmd(ctx, opts))
}

func (m *Model) prepareCommitCmd(ctx context.Context, opts orchestrator.CommitOptions) tea.Cmd {
	return func() tea.Msg {
		plan, err := m.eng.PrepareCommit(ctx, opts, true)
		return commitPlanReadyMsg{plan: plan, err: err}
	}
}

func (m *Model) executeCommitCmd(plan orchestrator.CommitPlan) tea.Cmd {
	return func() tea.Msg {
		res, err := m.eng.ExecuteCommit(plan)
		return commitExecResultMsg{res: res, err: err}
	}
}

func (m *Model) handleCommitPlanReady(msg commitPlanReadyMsg) {
	if m.commitCancel != nil {
		m.commitCancel()
		m.commitCancel = nil
	}
	m.commitPreparing = false
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			m.addInfo(orchestrator.LWarn, "■ Commit preparation cancelled.")
			return
		}
		m.addInfo(orchestrator.LError, "✗ "+msg.err.Error())
		return
	}
	cp := msg.plan
	m.commitPlan = &cp
	m.setMode(modeCommitConfirm)
}

func (m *Model) handleCommitExecResult(msg commitExecResultMsg) tea.Cmd {
	if msg.err != nil {
		m.addInfo(orchestrator.LError, "✗ Commit failed: "+msg.err.Error())
		return nil
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Committed %s (%d file(s)): %s", msg.res.Hash, len(msg.res.Files), firstLine(msg.res.Message)))
	return m.loadDiff()
}

func (m *Model) handleCommitConfirmKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if m.commitPlan == nil {
		m.setMode(modePrompt)
		return nil, true
	}
	switch strings.ToLower(k.String()) {
	case "y", "enter":
		plan := *m.commitPlan
		m.commitPlan = nil
		m.setMode(modePrompt)
		m.addInfo(orchestrator.LDim, "⏳ Committing selected files…")
		return m.executeCommitCmd(plan), true
	case "e":
		m.ta.SetValue(m.commitPlan.Message)
		m.ta.CursorEnd()
		m.setMode(modeCommitEdit)
		return nil, true
	case "n", "esc":
		m.cancelCommitModal()
		return nil, true
	}
	return nil, true
}

func (m *Model) handleCommitEditKey(k tea.KeyMsg) (tea.Cmd, bool) {
	switch k.String() {
	case "esc":
		m.ta.Reset()
		m.ta.SetHeight(1)
		m.setMode(modeCommitConfirm)
		return nil, true
	case "enter":
		msg := strings.TrimSpace(m.ta.Value())
		if msg == "" {
			m.setToast("Commit message cannot be empty")
			return nil, true
		}
		if m.commitPlan != nil {
			m.commitPlan.Message = msg
		}
		m.ta.Reset()
		m.ta.SetHeight(1)
		m.setMode(modeCommitConfirm)
		return nil, true
	}
	return nil, false
}

func (m *Model) cancelCommitModal() {
	m.commitPlan = nil
	m.ta.Reset()
	m.ta.SetHeight(1)
	m.setMode(modePrompt)
	m.addInfo(orchestrator.LDim, "Commit cancelled.")
}

func (m *Model) renderCommitConfirmModal(w int) string {
	p := m.commitPlan
	if p == nil {
		return ""
	}
	var lines []string
	lines = append(lines, sWarn.Bold(true).Render("✦ Selective Commit Confirmation ")+sDim.Render("["+p.Source+"]"))
	const maxShow = 8
	for i, f := range p.Files {
		if i >= maxShow {
			lines = append(lines, sDim.Render(fmt.Sprintf("  … +%d more file(s)", len(p.Files)-maxShow)))
			break
		}
		lines = append(lines, "  "+sOK.Render("+ ")+truncStr(f, max(10, w-6)))
	}
	if len(p.ExcludedProtected) > 0 {
		lines = append(lines, sWarn.Render("  ⚠ Excluded protected: "+truncStr(strings.Join(p.ExcludedProtected, ", "), max(10, w-26))))
	}
	lines = append(lines, sDim.Render("Message: ")+truncStr(firstLine(p.Message), max(10, w-12)))
	lines = append(lines,
		sKey.Render("y")+" Commit   "+
			sKey.Render("e")+" Edit message   "+
			sKey.Render("n")+" / "+sKey.Render("Esc")+" Cancel",
	)
	return sApproval.Width(max(10, w)).Render(strings.Join(lines, "\n"))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func splitCommandArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inQuote := byte(0)
	hasToken := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '\'', '"':
			inQuote = c
			hasToken = true
		case ' ', '\t', '\r', '\n':
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(c)
			hasToken = true
		}
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args
}

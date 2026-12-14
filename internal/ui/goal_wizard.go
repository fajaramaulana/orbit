package ui

import (
	"fmt"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

type goalWizardStep int

const (
	gwObjective goalWizardStep = iota
	gwCriteria
	gwVerify
	gwVerifyCustom
	gwBudget
	gwLaunch
)

type goalWizard struct {
	step         goalWizardStep
	minStep      goalWizardStep
	cursor       int
	objective    string
	criteriaRaw  string
	scopeMode    string
	verifyMode   string // auto | custom | skip
	verifyCustom string
	maxIter      int
}

type gwOption struct {
	label string
	desc  string
}

var gwVerifyOpts = []gwOption{
	{label: "Auto-detect repository (standard)", desc: "use detected repo verifier + standard scope"},
	{label: "Auto-detect + Strict Scope (minimal diff)", desc: "preserve full compatibility, avoid wide refactors"},
	{label: "Auto-detect + Open Refactor", desc: "allow structural cleanups when helpful"},
	{label: "Custom command…", desc: "specify a custom verification command for this goal"},
	{label: "Skip local verifier", desc: "rely solely on Gate 2 (independent Reviewer)"},
}

var gwBudgetOpts = []gwOption{
	{label: "5 iterations (Standard)", desc: "good for most features & bugfixes"},
	{label: "8 iterations (Medium)", desc: "multi-file features or complex refactors"},
	{label: "12 iterations (Deep Goal)", desc: "long-horizon execution with thorough verification"},
	{label: "3 iterations (Fast)", desc: "focused change with tight iteration cap"},
}

var gwLaunchOpts = []gwOption{
	{label: "Guided AI Interview → PLAN → Approve", desc: "AI clarifies DoD criteria & edge cases first (recommended)"},
	{label: "Direct to PLAN → Approve", desc: "skip interview, generate GOAL + SPEC + PLAN immediately"},
	{label: "Guided AI Interview → PLAN → Auto-Run", desc: "auto-approve loop once /done & PLAN are ready"},
	{label: "Full Autonomous (Plan → Auto-Run)", desc: "generate PLAN and run loop automatically"},
}

func (m *Model) openGoalWizard(initialObjective string) {
	if m.eng.Busy() {
		m.addInfo(orchestrator.LWarn, "Wait for the active process to finish or press Ctrl+C before starting /guided-goal.")
		return
	}
	cfg := m.eng.Config()
	obj := strings.TrimSpace(initialObjective)
	gw := &goalWizard{
		objective: obj,
		scopeMode: orchestrator.GoalScopeStandard,
		maxIter:   cfg.MaxIter,
	}
	if obj != "" {
		gw.step = gwCriteria
		gw.minStep = gwCriteria
	} else {
		gw.step = gwObjective
		gw.minStep = gwObjective
	}
	m.goalWiz = gw
	m.ta.Reset()
	m.ta.SetHeight(1)
	m.setMode(modeGoalWizard)
}

func (m *Model) closeGoalWizard() {
	m.goalWiz = nil
	m.ta.Reset()
	m.ta.SetHeight(1)
	m.setMode(modePrompt)
}

func (m *Model) goalWizardWantsText() bool {
	if m.mode != modeGoalWizard || m.goalWiz == nil {
		return false
	}
	switch m.goalWiz.step {
	case gwObjective, gwCriteria, gwVerifyCustom:
		return true
	default:
		return false
	}
}

func (m *Model) handleGoalWizardKey(k tea.KeyMsg) (tea.Cmd, bool) {
	gw := m.goalWiz
	if gw == nil {
		m.closeGoalWizard()
		return nil, true
	}

	if m.goalWizardWantsText() {
		return m.handleGoalWizardTextKey(k, gw)
	}
	return m.handleGoalWizardSelectKey(k, gw)
}

func (m *Model) handleGoalWizardTextKey(k tea.KeyMsg, gw *goalWizard) (tea.Cmd, bool) {
	switch k.String() {
	case "esc":
		m.stepBackGoalWizard(gw)
		return nil, true
	case "enter":
		val := strings.TrimSpace(m.ta.Value())
		switch gw.step {
		case gwObjective:
			if val == "" {
				m.addInfo(orchestrator.LWarn, "Enter a goal objective first (or press Esc to cancel).")
				return nil, true
			}
			gw.objective = val
			m.setGoalWizardStep(gwCriteria)
		case gwCriteria:
			gw.criteriaRaw = val
			m.setGoalWizardStep(gwVerify)
		case gwVerifyCustom:
			gw.verifyCustom = val
			if val == "" {
				gw.verifyMode = "auto"
			} else {
				gw.verifyMode = "custom"
			}
			m.setGoalWizardStep(gwBudget)
		}
		return nil, true
	}
	return nil, false
}

func (m *Model) handleGoalWizardSelectKey(k tea.KeyMsg, gw *goalWizard) (tea.Cmd, bool) {
	opts := gwOptionsForStep(gw.step)
	switch k.String() {
	case "esc":
		m.stepBackGoalWizard(gw)
		return nil, true
	case "up", "k", "ctrl+p":
		if gw.cursor > 0 {
			gw.cursor--
		}
		return nil, true
	case "down", "j", "ctrl+n":
		if gw.cursor < len(opts)-1 {
			gw.cursor++
		}
		return nil, true
	case "enter":
		return m.applyGoalWizardSelection(gw), true
	}
	return nil, true
}

func (m *Model) setGoalWizardStep(step goalWizardStep) {
	gw := m.goalWiz
	if gw == nil {
		return
	}
	gw.step = step
	gw.cursor = 0
	m.ta.Reset()
	m.ta.SetHeight(1)
	switch step {
	case gwObjective:
		m.ta.SetValue(gw.objective)
		m.ta.CursorEnd()
		m.ta.Focus()
	case gwCriteria:
		m.ta.SetValue(gw.criteriaRaw)
		m.ta.CursorEnd()
		m.ta.Focus()
	case gwVerifyCustom:
		m.ta.SetValue(gw.verifyCustom)
		m.ta.CursorEnd()
		m.ta.Focus()
	default:
		m.ta.Blur()
	}
	m.updatePlaceholder()
}

func (m *Model) stepBackGoalWizard(gw *goalWizard) {
	if gw.step <= gw.minStep {
		m.closeGoalWizard()
		return
	}
	switch gw.step {
	case gwCriteria:
		m.setGoalWizardStep(gwObjective)
	case gwVerify:
		m.setGoalWizardStep(gwCriteria)
	case gwVerifyCustom:
		m.setGoalWizardStep(gwVerify)
	case gwBudget:
		if gw.verifyMode == "custom" {
			m.setGoalWizardStep(gwVerifyCustom)
		} else {
			m.setGoalWizardStep(gwVerify)
		}
	case gwLaunch:
		m.setGoalWizardStep(gwBudget)
	}
}

func (m *Model) applyGoalWizardSelection(gw *goalWizard) tea.Cmd {
	switch gw.step {
	case gwVerify:
		switch gw.cursor {
		case 0:
			gw.scopeMode, gw.verifyMode = orchestrator.GoalScopeStandard, "auto"
			m.setGoalWizardStep(gwBudget)
		case 1:
			gw.scopeMode, gw.verifyMode = orchestrator.GoalScopeStrict, "auto"
			m.setGoalWizardStep(gwBudget)
		case 2:
			gw.scopeMode, gw.verifyMode = orchestrator.GoalScopeOpen, "auto"
			m.setGoalWizardStep(gwBudget)
		case 3:
			gw.scopeMode, gw.verifyMode = orchestrator.GoalScopeStandard, "custom"
			m.setGoalWizardStep(gwVerifyCustom)
		case 4:
			gw.scopeMode, gw.verifyMode = orchestrator.GoalScopeStandard, "skip"
			m.setGoalWizardStep(gwBudget)
		}
		return nil

	case gwBudget:
		budgets := []int{5, 8, 12, 3}
		if gw.cursor >= 0 && gw.cursor < len(budgets) {
			gw.maxIter = budgets[gw.cursor]
		}
		m.setGoalWizardStep(gwLaunch)
		return nil

	case gwLaunch:
		skipInterview := gw.cursor == 1 || gw.cursor == 3
		autoApprove := gw.cursor == 2 || gw.cursor == 3
		contract := gw.toContract(autoApprove)
		maxIter := gw.maxIter
		m.closeGoalWizard()
		m.addUser("🎯 /guided-goal " + contract.Objective)
		if err := m.eng.StartGuidedGoal(contract, maxIter, skipInterview); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
		}
		return m.switchTab(tabStream)
	}
	return nil
}

func (gw *goalWizard) toContract(autoApprove bool) orchestrator.GoalContract {
	var criteria []string
	for part := range strings.SplitSeq(gw.criteriaRaw, ";") {
		part = strings.TrimSpace(part)
		if part != "" {
			criteria = append(criteria, part)
		}
	}
	verifyCmd := ""
	switch gw.verifyMode {
	case "custom":
		verifyCmd = strings.TrimSpace(gw.verifyCustom)
	case "skip":
		verifyCmd = "skip"
	}
	return orchestrator.GoalContract{
		Objective:       strings.TrimSpace(gw.objective),
		SuccessCriteria: criteria,
		VerifyCmd:       verifyCmd,
		ScopeMode:       gw.scopeMode,
		AutoApprove:     autoApprove,
		Guided:          true,
	}
}

func gwOptionsForStep(step goalWizardStep) []gwOption {
	switch step {
	case gwVerify:
		return gwVerifyOpts
	case gwBudget:
		return gwBudgetOpts
	case gwLaunch:
		return gwLaunchOpts
	default:
		return nil
	}
}

func (m *Model) renderGoalWizard(w int) string {
	gw := m.goalWiz
	if gw == nil {
		return ""
	}
	var b strings.Builder
	title := "🎯 Guided Goal"
	stepTag := ""
	switch gw.step {
	case gwObjective:
		stepTag = "Step 1/5 — Final Objective"
	case gwCriteria:
		stepTag = "Step 2/5 — Success Criteria (Definition of Done)"
	case gwVerify:
		stepTag = "Step 3/5 — Scope & Verification Gate"
	case gwVerifyCustom:
		stepTag = "Step 3/5 — Custom Verification Command"
	case gwBudget:
		stepTag = "Step 4/5 — Iteration Budget"
	case gwLaunch:
		stepTag = "Step 5/5 — Execution Flow"
	}
	b.WriteString(sSel.Render(title))
	b.WriteString(sDim.Render("  " + stepTag))
	b.WriteByte('\n')

	if gw.objective != "" && gw.step != gwObjective {
		summary := "Goal: " + oneLine(gw.objective)
		if gw.criteriaRaw != "" && gw.step > gwCriteria {
			summary += " · Criteria: " + oneLine(gw.criteriaRaw)
		}
		if gw.step > gwVerify {
			vLabel := "auto"
			switch gw.verifyMode {
			case "custom":
				vLabel = gw.verifyCustom
			case "skip":
				vLabel = "skip"
			}
			summary += fmt.Sprintf(" · Verify: %s · Scope: %s", vLabel, gw.scopeMode)
		}
		if gw.step > gwBudget {
			summary += fmt.Sprintf(" · Budget: %d iter", gw.maxIter)
		}
		b.WriteString(sDim.Render("  " + truncStr(summary, max(10, w-4))))
		b.WriteByte('\n')
	}

	if m.goalWizardWantsText() {
		b.WriteString(m.ta.View())
		b.WriteByte('\n')
		hint := "  Enter next · Esc back/cancel"
		if total := taVisualLines(m.ta.Value(), m.ta.Width()); total > m.ta.Height() {
			hint = fmt.Sprintf("  ↕ %d/%d · ↑/↓ scroll · Enter next · Esc back/cancel", taCursorVisualLine(m.ta), total)
		}
		b.WriteString(sFaint.Render(hint))
		return sPicker.Width(max(10, w)).Render(b.String())
	}

	opts := gwOptionsForStep(gw.step)
	for i, opt := range opts {
		prefix := "  "
		labelStyle := sDim
		if i == gw.cursor {
			prefix = sSel.Render("❯ ")
			labelStyle = sSel
		}
		line := prefix + labelStyle.Render(opt.label)
		if opt.desc != "" {
			line += " " + sFaint.Render("— "+opt.desc)
		}
		b.WriteString(truncStr(line, max(10, w-4)))
		b.WriteByte('\n')
	}
	b.WriteString(sFaint.Render("  ↑/↓ select · Enter confirm · Esc back"))
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

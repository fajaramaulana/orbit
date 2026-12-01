package ui

import (
	"fmt"
	"strings"

	"orbit/internal/orchestrator"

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
	{label: "Auto-detect repository (standar)", desc: "pakai perintah verifikasi yang terdeteksi + scope standar"},
	{label: "Auto-detect + Scope Ketat (minimal diff)", desc: "jaga kompatibilitas penuh, hindari refactor luas"},
	{label: "Auto-detect + Bebas Refactor", desc: "izinkan perapian struktur bila dibutuhkan"},
	{label: "Custom command…", desc: "tentukan perintah verifikasi khusus untuk goal ini"},
	{label: "Lewati verifier lokal", desc: "hanya mengandalkan Gerbang 2 (Reviewer independen)"},
}

var gwBudgetOpts = []gwOption{
	{label: "5 iterasi (Standar)", desc: "cocok untuk mayoritas fitur & bugfix"},
	{label: "8 iterasi (Menengah)", desc: "fitur multi-file atau refactor kompleks"},
	{label: "12 iterasi (Deep Goal)", desc: "eksekusi panjang dengan banyak verifikasi"},
	{label: "3 iterasi (Cepat)", desc: "perubahan terfokus dengan iterasi singkat"},
}

var gwLaunchOpts = []gwOption{
	{label: "Guided AI Interview → PLAN → Approve", desc: "AI menggali kriteria sukses & edge case dulu (disarankan)"},
	{label: "Langsung Susun PLAN → Approve", desc: "lewati interview, langsung buat GOAL + SPEC + PLAN"},
	{label: "Guided AI Interview → PLAN → Auto-Run", desc: "auto-approve loop setelah /done & PLAN siap"},
	{label: "Full Autonomous (Plan → Auto-Run)", desc: "langsung susun PLAN lalu jalankan loop otomatis"},
}

func (m *Model) openGoalWizard(initialObjective string) {
	if m.eng.Busy() {
		m.addInfo(orchestrator.LWarn, "Tunggu proses aktif selesai atau hentikan dengan Ctrl+C sebelum memulai /guided-goal.")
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
				m.addInfo(orchestrator.LWarn, "Tulis objektif goal terlebih dahulu (atau Esc untuk batal).")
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
		stepTag = "Langkah 1/5 — Objektif Akhir"
	case gwCriteria:
		stepTag = "Langkah 2/5 — Kriteria Sukses (Definition of Done)"
	case gwVerify:
		stepTag = "Langkah 3/5 — Scope & Verification Gate"
	case gwVerifyCustom:
		stepTag = "Langkah 3/5 — Custom Verification Command"
	case gwBudget:
		stepTag = "Langkah 4/5 — Iteration Budget"
	case gwLaunch:
		stepTag = "Langkah 5/5 — Alur Eksekusi"
	}
	b.WriteString(sSel.Render(title))
	b.WriteString(sDim.Render("  " + stepTag))
	b.WriteByte('\n')

	if gw.objective != "" && gw.step != gwObjective {
		summary := "Tujuan: " + oneLine(gw.objective)
		if gw.criteriaRaw != "" && gw.step > gwCriteria {
			summary += " · Kriteria: " + oneLine(gw.criteriaRaw)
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
		b.WriteString(sFaint.Render("  Enter lanjut · Esc kembali/batal"))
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
	b.WriteString(sFaint.Render("  ↑/↓ pilih · Enter konfirmasi · Esc kembali"))
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

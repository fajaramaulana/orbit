package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/verifier"
)

// Goal scope guardrail presets used by Guided Goal sessions.
const (
	GoalScopeStrict   = "strict"
	GoalScopeStandard = "standard"
	GoalScopeOpen     = "open"
)

// GoalContract defines the verifiable target contract for a Guided Goal session.
type GoalContract struct {
	Objective       string   `json:"objective"`
	SuccessCriteria []string `json:"success_criteria,omitempty"`
	OutOfScope      string   `json:"out_of_scope,omitempty"`
	VerifyCmd       string   `json:"verify_cmd,omitempty"` // "" = auto-detect repo, "skip" = skip local verifier
	ScopeMode       string   `json:"scope_mode,omitempty"` // strict | standard | open
	AutoApprove     bool     `json:"auto_approve,omitempty"`
	Guided          bool     `json:"guided,omitempty"`
}

// FormatGoalMD renders a canonical Markdown Goal Contract persisted as GOAL.md
// inside the session directory.
func FormatGoalMD(g GoalContract, maxIter int) string {
	var b strings.Builder
	b.WriteString("# GOAL\n\n")
	b.WriteString("## Objective\n")
	b.WriteString(strings.TrimSpace(g.Objective))
	b.WriteString("\n\n")

	b.WriteString("## Success Criteria (Definition of Done)\n")
	criteria := cleanCriteria(g.SuccessCriteria)
	if len(criteria) > 0 {
		for _, c := range criteria {
			fmt.Fprintf(&b, "- [ ] %s\n", c)
		}
	} else {
		b.WriteString("- [ ] Implementation satisfies the full objective without regressions\n")
		b.WriteString("- [ ] Unit tests and local verification pass cleanly\n")
		b.WriteString("- [ ] Independent reviewer approves the final result (VERDICT: APPROVE)\n")
	}
	b.WriteByte('\n')

	scopeDesc := "Standard (focused changes + unit tests)"
	switch strings.ToLower(strings.TrimSpace(g.ScopeMode)) {
	case GoalScopeStrict:
		scopeDesc = "Strict (minimal diff, full backwards compatibility)"
	case GoalScopeOpen:
		scopeDesc = "Flexible (structural refactors allowed when helpful)"
	}
	b.WriteString("## Scope & Guardrails\n")
	fmt.Fprintf(&b, "- **Scope Mode:** %s\n", scopeDesc)
	if out := strings.TrimSpace(g.OutOfScope); out != "" {
		fmt.Fprintf(&b, "- **Out of Scope / Boundaries:** %s\n", out)
	}
	verifyDesc := "Auto-detect repository"
	switch strings.TrimSpace(g.VerifyCmd) {
	case "":
	case "skip", "SKIP":
		verifyDesc = "Skipped (relies on independent Reviewer)"
	default:
		verifyDesc = "`" + strings.TrimSpace(g.VerifyCmd) + "`"
	}
	fmt.Fprintf(&b, "- **Verification Gate:** %s\n", verifyDesc)
	fmt.Fprintf(&b, "- **Iteration Budget:** %d max iterations\n", max(1, maxIter))
	fmt.Fprintf(&b, "- **Approval Gate:** %s\n", ternaryStr(g.AutoApprove, "Auto-approve once PLAN is ready", "Manual user approval ([Y] Approve)"))
	return b.String()
}

// FormatGoalSpecMD builds an initial SPEC.md directly from a GoalContract when
// the user chooses to skip the interactive Guided Interview step.
func FormatGoalSpecMD(g GoalContract, repo RepoInfo) string {
	var b strings.Builder
	b.WriteString("# SPEC\n\n")
	b.WriteString("## Objective Summary\n")
	b.WriteString(strings.TrimSpace(g.Objective))
	b.WriteString("\n\n## Repository Context\n")
	fmt.Fprintf(&b, "- Repo: `%s`", repo.Name)
	if repo.Branch != "" {
		fmt.Fprintf(&b, " (branch `%s`)", repo.Branch)
	}
	b.WriteString("\n\n## Success Criteria\n")
	criteria := cleanCriteria(g.SuccessCriteria)
	if len(criteria) > 0 {
		for _, c := range criteria {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	} else {
		b.WriteString("- All changes implemented cleanly and passing local verification and independent review.\n")
	}
	if out := strings.TrimSpace(g.OutOfScope); out != "" {
		b.WriteString("\n## Constraints (Out of Scope)\n")
		b.WriteString(out)
		b.WriteByte('\n')
	}
	return b.String()
}

func cleanCriteria(in []string) []string {
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(strings.TrimPrefix(s, "- [ ]"))
		s = strings.TrimSpace(strings.TrimPrefix(s, "- "))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func ternaryStr(cond bool, t, f string) string {
	if cond {
		return t
	}
	return f
}

// StartGuidedGoal creates a goal-driven session backed by GOAL.md and either
// opens the Goal Interviewer or jumps directly into Planning/Execution.
func (e *Engine) StartGuidedGoal(g GoalContract, maxIter int, skipInterview bool) error {
	g.Objective = strings.TrimSpace(g.Objective)
	if g.Objective == "" {
		return errors.New("empty goal objective")
	}
	if strings.TrimSpace(g.ScopeMode) == "" {
		g.ScopeMode = GoalScopeStandard
	}
	g.Guided = true

	cfg := e.Config()
	if maxIter <= 0 {
		maxIter = cfg.MaxIter
	}

	return e.startJob("goal", func(ctx context.Context) error {
		s, err := NewSession(e.Repo(), g.Objective, maxIter)
		if err != nil {
			return fmt.Errorf("failed to create goal session: %w", err)
		}
		gCopy := g
		gCopy.SuccessCriteria = cleanCriteria(g.SuccessCriteria)
		goalMD := FormatGoalMD(gCopy, maxIter)
		s.Goal = &gCopy
		s.Discovery = append(s.Discovery, Message{
			Role: "user",
			Text: formatInitialGoalPrompt(gCopy),
			At:   time.Now(),
		})
		if err := s.WriteDoc("GOAL.md", goalMD); err != nil {
			return fmt.Errorf("failed to save GOAL.md: %w", err)
		}
		if err := s.Save(); err != nil {
			return fmt.Errorf("failed to save goal session: %w", err)
		}
		s.AppendTimeline("START_GOAL objective=%q max_iter=%d skip_interview=%v auto_approve=%v",
			oneLineStr(gCopy.Objective, 80), maxIter, skipInterview, gCopy.AutoApprove)

		e.mu.Lock()
		e.sess = s
		e.mu.Unlock()
		e.resetRateLimits()

		e.emit(ClearMsg{})
		e.info(LSuccess, "🎯 Guided Goal active (session %s, budget %d iterations)", s.ID, maxIter)
		e.info(LDim, "Contract: %s/GOAL.md", s.Dir())
		e.emit(MarkdownMsg{Body: goalMD})
		e.emit(DocsMsg{Goal: goalMD})

		if !skipInterview {
			return e.interview(ctx)
		}

		specMD := FormatGoalSpecMD(gCopy, e.Repo())
		if err := s.WriteDoc("SPEC.md", specMD); err != nil {
			return fmt.Errorf("failed to save SPEC.md: %w", err)
		}
		e.update(func(s *Session) {
			s.Phase = PhasePlan
			s.Status = StatusPlanning
		})
		s.AppendTimeline("SPEC written from goal contract (%d bytes)", len(specMD))
		e.emit(DocsMsg{Goal: goalMD, Spec: specMD})
		return e.planPhase(ctx, "")
	})
}

func formatInitialGoalPrompt(g GoalContract) string {
	var b strings.Builder
	b.WriteString(g.Objective)
	if len(g.SuccessCriteria) > 0 {
		b.WriteString("\n\nInitial success criteria:\n")
		for _, c := range g.SuccessCriteria {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	if strings.TrimSpace(g.OutOfScope) != "" {
		fmt.Fprintf(&b, "\nScope boundaries: %s\n", g.OutOfScope)
	}
	return b.String()
}

func goalSection(s *Session) string {
	if s == nil {
		return ""
	}
	doc := strings.TrimSpace(s.ReadDoc("GOAL.md"))
	if doc == "" {
		return ""
	}
	return "# GOAL CONTRACT (GOAL.md)\n" + doc
}

func (e *Engine) activeVerifyPlan() verifier.Plan {
	s := e.session()
	if s != nil && s.Goal != nil {
		cmd := strings.TrimSpace(s.Goal.VerifyCmd)
		if cmd != "" {
			if strings.EqualFold(cmd, "skip") {
				return verifier.Plan{Stacks: []string{"goal-skip"}}
			}
			return verifier.DetectWithOverride(e.Repo().Cwd, cmd)
		}
	}
	vp := e.VerifyPlan()
	for _, st := range vp.Stacks {
		if st == "custom" {
			return vp
		}
	}
	repo := e.Repo()
	if override := e.Config().VerifyCmdForRepo(repo); override != "" {
		return verifier.DetectWithOverride(repo.Cwd, override)
	}
	if len(verifier.SubModules(repo.Cwd)) > 0 {
		return verifier.DetectForChanges(repo.Cwd, "")
	}
	return vp
}

// ActiveGoalPath returns the path to the active session's GOAL.md (if any).
func (e *Engine) ActiveGoalPath() string {
	s := e.session()
	if s == nil {
		return ""
	}
	p := filepath.Join(s.Dir(), "GOAL.md")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// ReloadGoalFromDisk refreshes the UI Plan tab after editing GOAL.md in $EDITOR.
func (e *Engine) ReloadGoalFromDisk() bool {
	s := e.session()
	if s == nil {
		return false
	}
	goal, spec, plan := s.ReadDoc("GOAL.md"), s.ReadDoc("SPEC.md"), s.ReadDoc("PLAN.md")
	s.AppendTimeline("GOAL reloaded after external editor (%d bytes)", len(goal))
	e.emit(DocsMsg{Goal: goal, Spec: spec, Plan: plan})
	e.emitStatus()
	return true
}

// DeleteSession removes a saved session directory from disk (refusing if busy
// or if it is the currently active session while running).
func (e *Engine) DeleteSession(id string) error {
	if e.Busy() {
		return ErrBusy
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("empty session ID")
	}
	dir := filepath.Join(SessionsRoot(e.Repo()), id)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("session %s not found", id)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("failed to delete session %s: %w", id, err)
	}
	e.mu.Lock()
	if e.sess != nil && e.sess.ID == id {
		e.sess = nil
		e.phase = PhaseIdle
		e.verify, e.verdict = "-", "-"
	}
	e.mu.Unlock()
	e.emitStatus()
	return nil
}

// ActiveGoal returns a copy of the active session's GoalContract and GOAL.md.
func (e *Engine) ActiveGoal() (*GoalContract, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess == nil {
		return nil, ""
	}
	var g *GoalContract
	if e.sess.Goal != nil {
		cp := *e.sess.Goal
		g = &cp
	}
	return g, e.sess.ReadDoc("GOAL.md")
}

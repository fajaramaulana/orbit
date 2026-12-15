package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
)

// StartTask begins Phase 1 (Discovery) for a new task.
func (e *Engine) StartTask(task string) error {
	task = strings.TrimSpace(task)
	if task == "" {
		return errors.New("empty task")
	}
	return e.startJob("discovery", func(ctx context.Context) error {
		cfg := e.Config()
		s, err := NewSession(e.Repo(), task, cfg.MaxIter)
		if err != nil {
			return fmt.Errorf("failed to create session: %w", err)
		}
		s.Discovery = append(s.Discovery, Message{Role: "user", Text: e.ExpandContextMentions(task), At: time.Now()})
		if err := s.Save(); err != nil {
			return fmt.Errorf("failed to save session: %w", err)
		}
		s.AppendTimeline("START task=%q", task)
		e.mu.Lock()
		e.sess = s
		e.mu.Unlock()
		e.info(LDim, "Session %s · state: %s", s.ID, s.Dir())
		if IsDetailedTaskPrompt(task) {
			s.AppendTimeline("FAST_TRACK detailed prompt -> SPEC+PLAN")
			e.info(LInfo, "⚡ Detailed prompt detected — fast-tracking straight to PLAN (skipping Discovery to save tokens).")
			if err := e.writeSpec(ctx); err != nil {
				return err
			}
			return e.planPhase(ctx, "")
		}
		return e.interview(ctx)
	})
}

// Reply sends a discovery answer to the interviewer. If the interviewer has
// already signaled STATUS: READY and the user replies with a short affirmative
// confirmation ("ok", "lanjut", "yes", "go", etc.), Orbit proceeds straight to
// SPEC & PLAN instead of wasting another interviewer turn.
func (e *Engine) Reply(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	s := e.session()
	if s == nil || (s.Status != StatusDiscovery && s.Status != StatusInterrupted && s.Status != StatusPaused) {
		return errors.New("no active discovery session")
	}
	if discoveryIsReady(s) && isDiscoveryProceedReply(text) {
		e.info(LInfo, "✓ Proceeding to SPEC & PLAN…")
		return e.FinishDiscovery()
	}
	return e.startJob("discovery", func(ctx context.Context) error {
		expanded := e.ExpandContextMentions(text)
		e.update(func(s *Session) {
			s.Status = StatusDiscovery
			s.Discovery = append(s.Discovery, Message{Role: "user", Text: expanded, At: time.Now()})
		})
		return e.interview(ctx)
	})
}

func discoveryIsReady(s *Session) bool {
	if s == nil || len(s.Discovery) == 0 {
		return false
	}
	last := s.Discovery[len(s.Discovery)-1]
	return last.Role == "assistant" && strings.Contains(last.Text, "STATUS: READY")
}

func isDiscoveryProceedReply(text string) bool {
	norm := strings.ToLower(strings.TrimSpace(text))
	norm = strings.TrimRight(norm, ".!?,")
	norm = strings.Join(strings.Fields(norm), " ")
	switch norm {
	case "ok", "oke", "okay", "k", "y", "ya", "yes", "yep", "yup",
		"lanjut", "lanjutkan", "gas", "gaskeun", "go", "go ahead",
		"proceed", "continue", "next", "done", "siap", "approve", "lgtm",
		"ok lanjut", "oke lanjut", "ya lanjut", "yes proceed", "ok proceed", "ok go":
		return true
	}
	return false
}

// FinishDiscovery (/done) writes SPEC.md and moves to Phase 2.
func (e *Engine) FinishDiscovery() error {
	if s := e.session(); s == nil || s.Phase != PhaseDiscovery {
		return errors.New("/done is only valid during the DISCOVERY phase")
	}
	return e.startJob("spec", func(ctx context.Context) error {
		if err := e.writeSpec(ctx); err != nil {
			return err
		}
		return e.planPhase(ctx, "")
	})
}

// RevisePlan asks the planner to revise PLAN.md with user feedback.
func (e *Engine) RevisePlan(feedback string) error {
	feedback = strings.TrimSpace(feedback)
	if feedback == "" {
		return errors.New("empty revision feedback")
	}
	return e.startJob("plan", func(ctx context.Context) error { return e.planPhase(ctx, feedback) })
}

// Approve starts the autonomous loop (Phases 3–5).
func (e *Engine) Approve() error {
	s := e.session()
	if s == nil || s.ReadDoc("PLAN.md") == "" {
		return errors.New("no PLAN available to approve")
	}
	return e.startJob("loop", func(ctx context.Context) error {
		e.update(func(s *Session) {
			s.Status = StatusRunning
			s.PauseReason = ""
		})
		s.AppendTimeline("PLAN APPROVED")
		return e.loop(ctx)
	})
}

// CancelPlan returns to idle without running the loop.
func (e *Engine) CancelPlan() {
	e.update(func(s *Session) { s.Status = StatusCancelled })
	e.displayPhase(PhaseIdle)
	e.info(LWarn, "Plan cancelled — returning to IDLE.")
	e.awaitMode(AwaitIdle, "")
}

// Quick runs a one-shot agy prompt outside the 5-phase cycle.
func (e *Engine) Quick(prompt string) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return errors.New("usage: /quick <prompt>")
	}
	return e.startJob("quick", func(ctx context.Context) error {
		cfg := e.Config()
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: "⚡ QUICK · " + cfg.FastModel})
		promptBody := "# REQUEST\n" + e.ExpandContextMentions(prompt)
		if bashCtx := e.consumeBashContexts(); bashCtx != "" {
			promptBody = bashCtx + "\n\n" + promptBody
		}
		_, err := e.runAgent(ctx, agentRun{
			role:   prompts.Quick,
			model:  cfg.FastModel,
			chain:  cfg.EffectiveFastChain(),
			mode:   cfg.CoderMode,
			prompt: prompts.Compose(prompts.Quick, e.repoContext(), promptBody),
			note:   "one-shot",
		})
		if err != nil {
			return err
		}
		e.info(LSuccess, "✓ Quick complete.")
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

// Verify (/verify) runs the local verifier manually.
func (e *Engine) Verify() error {
	return e.startJob("verify", func(ctx context.Context) error {
		prev := e.Snapshot().Phase
		e.setPhaseDisplayOnly(PhaseVerify, "Gate 1 · Local verification (manual)")
		rep := e.runVerifier(ctx, "manual-verify.log")
		e.displayPhase(prev)
		if rep.Canceled {
			return context.Canceled
		}
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

// NewTask (/new) clears the current session from the UI.
func (e *Engine) NewTask() error {
	if e.Busy() {
		return ErrBusy
	}
	e.mu.Lock()
	e.sess = nil
	e.phase = PhaseIdle
	e.curModel = ""
	e.verify, e.verdict = "-", "-"
	e.steerQueue = nil
	e.bashCtxs = nil
	e.pinnedFiles = nil
	e.directConv = ""
	e.askConv = ""
	e.lastInputTokens = 0
	e.telemetry = SessionTelemetry{}
	e.mu.Unlock()
	e.resetRateLimits()
	e.emit(ClearMsg{})
	e.awaitMode(AwaitIdle, "")
	return nil
}

// SetModels updates and persists the heavy/fast pair.
func (e *Engine) SetModels(heavy, fast string) error {
	e.mu.Lock()
	if heavy != "" {
		e.cfg.HeavyModel = heavy
	}
	if fast != "" {
		e.cfg.FastModel = fast
	}
	e.cfg.normalize()
	cfg := e.cfg
	e.mu.Unlock()
	e.resetRateLimits()
	e.emitStatus()
	return SaveConfig(cfg)
}

// SetPhaseModels updates and persists optional per-phase overrides (planner_model
// and coder_model). Pass "" to leave a field unchanged, or "-"/"default"/"none"
// to clear the override back to the heavy/fast default.
func (e *Engine) SetPhaseModels(planner, coder string) error {
	norm := func(v string) (string, bool) {
		v = strings.TrimSpace(v)
		if v == "" {
			return "", false
		}
		switch strings.ToLower(v) {
		case "-", "default", "none", "clear":
			return "", true
		default:
			return v, true
		}
	}
	e.mu.Lock()
	if p, ok := norm(planner); ok {
		e.cfg.PlannerModel = p
	}
	if c, ok := norm(coder); ok {
		e.cfg.CoderModel = c
	}
	e.cfg.normalize()
	cfg := e.cfg
	e.mu.Unlock()
	e.resetRateLimits()
	e.emitStatus()
	return SaveConfig(cfg)
}

// Sessions lists resumable sessions for this repo.
func (e *Engine) Sessions() []*Session { return ListSessions(e.Repo(), true) }

// ChangedFiles returns currently modified/staged/deleted/untracked files in the git repo.
func (e *Engine) ChangedFiles() []ChangedFile {
	repo := e.Repo()
	if !repo.IsGit {
		return nil
	}
	return GitChangedFiles(repo.Root)
}

// RevertFile restores a single changed file to the latest session snapshot (or
// HEAD if no snapshot exists or forceHead is requested via "--head <path>")
// without discarding other edits or resetting the iteration.
func (e *Engine) RevertFile(arg string) (string, error) {
	if e.Busy() {
		return "", ErrBusy
	}
	repo := e.Repo()
	if !repo.IsGit {
		return "", ErrNotGitRepo
	}
	arg = strings.TrimSpace(arg)
	forceHead := false
	if strings.HasPrefix(arg, "--head ") {
		forceHead = true
		arg = strings.TrimSpace(strings.TrimPrefix(arg, "--head "))
	}
	if arg == "" {
		return "", errors.New("usage: /revert <path>")
	}
	snapHash := ""
	source := "HEAD"
	if !forceHead {
		if s := e.session(); s != nil && len(s.Snapshots) > 0 {
			last := s.Snapshots[len(s.Snapshots)-1]
			snapHash = last.Hash
			source = fmt.Sprintf("snapshot iter %d (%s)", last.Iter, short(last.Hash))
		}
	}
	if err := RevertFile(repo.Root, arg, snapHash); err != nil {
		return "", err
	}
	e.RefreshRepo()
	if s := e.session(); s != nil {
		s.AppendTimeline("REVERT_FILE path=%s source=%s", arg, source)
	}
	e.emitStatus()
	return source, nil
}

// Snapshots returns recorded pre-iteration git snapshots for the active session.
func (e *Engine) Snapshots() []SnapshotMeta {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess == nil {
		return nil
	}
	out := make([]SnapshotMeta, len(e.sess.Snapshots))
	copy(out, e.sess.Snapshots)
	return out
}

// Rewind restores the working tree to the git snapshot captured before iter.
func (e *Engine) Rewind(iter int) error {
	if e.Busy() {
		return ErrBusy
	}
	s := e.session()
	if s == nil {
		return errors.New("no active session to /rewind")
	}
	repo := e.Repo()
	if !repo.IsGit {
		return ErrNotGitRepo
	}
	var target *SnapshotMeta
	for i := range s.Snapshots {
		if s.Snapshots[i].Iter == iter {
			cp := s.Snapshots[i]
			target = &cp
			break
		}
	}
	if target == nil {
		return fmt.Errorf("snapshot for iteration %d not found", iter)
	}
	if err := RestoreGitSnapshot(repo.Root, target.Hash); err != nil {
		return err
	}
	e.update(func(s *Session) {
		s.CompletedIter = iter - 1
		s.CurrentIter = iter - 1
		s.ResumeAt = ""
		s.ForceReset = true
		s.LastFailure = ""
		s.LastFeedback = ""
		s.VerifyStatus = "-"
		s.Verdict = "-"
		s.Status = StatusPaused
		s.PauseReason = fmt.Sprintf("rewound to pre-iteration %d snapshot (%s)", iter, short(target.Hash))
		s.AppendTimeline("REWIND iter=%d hash=%s", iter, short(target.Hash))
	})
	e.displayPhase(PhaseIdle)
	e.info(LSuccess, "↺ Working tree restored to pre-iteration %d snapshot (%s). Check with /diff or continue with /resume.", iter, short(target.Hash))
	e.awaitMode(AwaitIdle, "")
	return nil
}

// Compact (/compact [focus]) builds a structured handoff summary, resets saved
// conversation IDs, and forces the next turn to start cleanly with the handoff.
func (e *Engine) Compact(focus ...string) error {
	if e.Busy() {
		return ErrBusy
	}
	s := e.session()
	if s == nil {
		return errors.New("no active session to /compact")
	}
	focusText := ""
	if len(focus) > 0 {
		focusText = strings.TrimSpace(strings.Join(focus, " "))
	}
	note := fmt.Sprintf("Manual compaction at %s", time.Now().Format("15:04:05"))
	if focusText != "" {
		note += " · focus: " + focusText
	}
	var handoff string
	var writeErr error
	cwd := e.Repo().Cwd
	e.update(func(s *Session) {
		s.ConvInterviewer = ""
		s.ConvPlanner = ""
		s.ConvCoder = ""
		s.ForceReset = true
		s.CompactionNote = note
		handoff = BuildCompactionHandoff(s, cwd)
		writeErr = s.WriteDoc("COMPACT.md", handoff)
		s.AppendTimeline("COMPACT (%d bytes) focus=%q", len(handoff), focusText)
	})
	if writeErr != nil {
		return fmt.Errorf("failed to write COMPACT.md: %w", writeErr)
	}
	e.emit(MarkdownMsg{Body: "## 🗜️ Compaction Handoff\n\n" + handoff})
	e.info(LSuccess, "✓ Context compacted & conversations reset. Next iteration will use the structured handoff.")
	return nil
}

// Resume continues a checkpointed session.
func (e *Engine) Resume(id string) error {
	if e.Busy() {
		return ErrBusy
	}
	s, err := LoadSession(e.Repo(), id)
	if err != nil {
		for _, cs := range ListAllSessions(id) {
			if cs.SessionID == id {
				return fmt.Errorf("session %s belongs to %s (current dir: %s) — run: %s", id, cs.RepoPath, e.Repo().Cwd, cs.ResumeCommand)
			}
		}
		return fmt.Errorf("failed to load session %s: %w", id, err)
	}
	e.mu.Lock()
	activeProv := "agy"
	if e.provider != nil {
		activeProv = e.provider.Name()
	}
	e.sess = s
	if s.ExecMode != "" {
		e.execMode = s.ExecMode
	}
	sessProv := strings.TrimSpace(s.Provider)
	if sessProv == "" && sessionHasConversations(s) {
		sessProv = "agy"
	}
	if sessProv != "" && !strings.EqualFold(sessProv, activeProv) {
		e.resetProviderStateLocked(activeProv)
	} else {
		if s.Provider == "" {
			s.Provider = activeProv
			_ = s.Save()
		}
		e.directConv = s.ConvDirect
		e.askConv = s.ConvAsk
	}
	e.pinnedFiles = append([]string(nil), s.PinnedFiles...)
	if s.Telemetry != nil {
		e.telemetry = s.Telemetry.Clone()
	} else {
		e.telemetry = SessionTelemetry{}
	}
	e.mu.Unlock()
	e.resetRateLimitsOnResume()
	e.emit(ClearMsg{})
	e.info(LInfo, "↻ Resuming session %s (%s, phase %s, iteration %d/%d)", s.ID, s.Status, s.Phase, s.CompletedIter, s.MaxIter)
	e.emit(MarkdownMsg{Body: "**Task:** " + s.Task})
	if s.PauseReason != "" {
		e.info(LDim, "Previous stop reason: %s", s.PauseReason)
	}
	goalDoc, spec, plan := s.ReadDoc("GOAL.md"), s.ReadDoc("SPEC.md"), s.ReadDoc("PLAN.md")
	e.emit(DocsMsg{Goal: goalDoc, Spec: spec, Plan: plan})
	s.AppendTimeline("RESUME from status=%s phase=%s", s.Status, s.Phase)

	switch s.Phase {
	case PhaseCode, PhaseVerify, PhaseReview:
		return e.startJob("loop", func(ctx context.Context) error {
			cfg := e.Config()
			e.update(func(s *Session) {
				if s.CompletedIter < 0 {
					s.CompletedIter = 0
				}
				if s.CompletedIter >= s.MaxIter {
					s.MaxIter = s.CompletedIter + cfg.MaxIter
				}
				s.Status = StatusRunning
				s.PauseReason = ""
				s.ForceReset = true // conversation may be stale; inject condensed context
			})
			return e.loop(ctx)
		})
	case PhasePlan:
		if plan != "" && s.Status != StatusPlanning {
			e.update(func(s *Session) { s.Status = StatusAwaitApprov; s.PauseReason = "" })
			e.setPhase(PhasePlan, "")
			e.emit(MarkdownMsg{Body: plan})
			e.awaitMode(AwaitApproval, "")
			return nil
		}
		return e.startJob("plan", func(ctx context.Context) error {
			if spec == "" {
				if err := e.writeSpec(ctx); err != nil {
					return err
				}
			}
			return e.planPhase(ctx, "")
		})
	case PhaseIdle:
		if s.ExecMode == ModeAsk || s.ExecMode == ModeDirect {
			e.displayPhase(PhaseIdle)
			if t := s.DirectTranscript(); t != "" {
				e.emit(MarkdownMsg{Body: t})
			}
			e.awaitMode(AwaitIdle, fmt.Sprintf("Resumed %s session — continue typing to follow up.", s.ExecMode))
			return nil
		}
		fallthrough
	default: // DISCOVERY / IDLE
		var expandedTask string
		if len(s.Discovery) == 0 && strings.TrimSpace(s.Task) != "" {
			expandedTask = e.ExpandContextMentions(s.Task)
		}
		e.update(func(s *Session) {
			s.Status = StatusDiscovery
			s.Phase = PhaseDiscovery
			s.PauseReason = ""
			if len(s.Discovery) == 0 && expandedTask != "" {
				s.Discovery = append(s.Discovery, Message{
					Role: "user",
					Text: expandedTask,
					At:   time.Now(),
				})
			}
		})
		e.setPhase(PhaseDiscovery, "")
		s = e.session()
		if t := s.Transcript(); t != "" {
			e.emit(MarkdownMsg{Body: t})
		}
		n := len(s.Discovery)
		if n == 0 {
			e.awaitMode(AwaitDiscovery, "Enter your task or details, or type /done to generate PLAN.")
			return nil
		}
		if s.Discovery[n-1].Role == "user" {
			return e.startJob("discovery", e.interview)
		}
		e.awaitMode(AwaitDiscovery, "Continue answering, or type /done to generate PLAN.")
		return nil
	}
}

// RetryLast retries the last turn or iteration for the active session (even
// when status is paused, interrupted, or max_iter) or the last direct/ask run.
func (e *Engine) RetryLast() error {
	if e.Busy() {
		return ErrBusy
	}
	s := e.session()
	if s == nil {
		e.mu.Lock()
		mode, prompt, model := e.lastDirectMode, e.lastDirectPrompt, e.lastDirectModel
		e.mu.Unlock()
		if prompt == "" {
			return errors.New("nothing to retry yet")
		}
		return e.RunDirectPrompt(mode, prompt, model)
	}
	e.resetRateLimitsOnResume()
	switch s.Phase {
	case PhaseDiscovery:
		e.update(func(s *Session) {
			s.Status = StatusDiscovery
			s.PauseReason = ""
		})
		if n := len(s.Discovery); n > 0 && s.Discovery[n-1].Role == "user" {
			return e.startJob("discovery", e.interview)
		}
		if e.currentAwait() == AwaitDiscovery && discoveryIsReady(s) {
			return e.FinishDiscovery()
		}
		if len(s.Discovery) == 0 {
			return errors.New("nothing to retry in discovery")
		}
		return e.startJob("discovery", e.interview)
	case PhasePlan:
		e.update(func(s *Session) {
			s.Status = StatusPlanning
			s.PauseReason = ""
		})
		return e.startJob("plan", func(ctx context.Context) error {
			if s.ReadDoc("SPEC.md") == "" {
				if err := e.writeSpec(ctx); err != nil {
					return err
				}
			}
			return e.planPhase(ctx, "")
		})
	case PhaseCode, PhaseVerify, PhaseReview:
		return e.startJob("loop", func(ctx context.Context) error {
			cfg := e.Config()
			e.update(func(s *Session) {
				if s.CompletedIter >= s.MaxIter {
					s.MaxIter = s.CompletedIter + cfg.MaxIter
				}
				s.Status = StatusRunning
				s.PauseReason = ""
				s.ForceReset = true
			})
			return e.loop(ctx)
		})
	case PhaseIdle:
		if s.ExecMode == ModeAsk || s.ExecMode == ModeDirect {
			e.mu.Lock()
			prompt, model := e.lastDirectPrompt, e.lastDirectModel
			e.mu.Unlock()
			if prompt == "" {
				for i := len(s.DirectHistory) - 1; i >= 0; i-- {
					if s.DirectHistory[i].Role == "user" {
						prompt = s.DirectHistory[i].Text
						break
					}
				}
			}
			if prompt != "" {
				return e.RunDirectPrompt(s.ExecMode, prompt, model)
			}
		}
		return errors.New("nothing to retry in current phase")
	default:
		return errors.New("nothing to retry in current phase")
	}
}

func (e *Engine) currentAwait() InputMode {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.await
}

func (e *Engine) setPhaseDisplayOnly(p Phase, title string) {
	e.displayPhase(p)
	if title != "" {
		e.emit(PhaseMsg{Phase: p, Title: title})
	}
}

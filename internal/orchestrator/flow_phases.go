package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/verifier"
)

const (
	capSpec       = 8 * 1024
	capPlan       = 10 * 1024
	capDiff       = 28 * 1024
	capUntracked  = 8 * 1024
	capFeedback   = 6 * 1024
	capTranscript = 16 * 1024
	capOrigTask   = 6 * 1024
)

var (
	detailedFilePathRe = regexp.MustCompile(`(?i)(?:^|[\s(` + "`" + `"'\[])(?:(?:[a-z0-9_.-]+/)+[a-z0-9_.-]+\.(?:go|ts|tsx|js|jsx|py|rs|java|kt|rb|php|md|toml|yaml|yml|json|sql|sh|css|html)|[a-z0-9_.-]+\.(?:go|ts|tsx|js|jsx|py|rs))`)
	detailedListItemRe = regexp.MustCompile(`(?m)^\s*(?:\d+[.)]\s+|[-*]\s+)`)
	detailedVerifyRe   = regexp.MustCompile(`(?i)\b(go test|go vet|npm test|pnpm test|pytest|cargo test|unit test|verifikasi|verify|make install|make test)\b`)
)

// IsDetailedTaskPrompt reports whether task already reads like a concrete,
// structured specification (target file paths, checklist/steps, or explicit
// verification criteria), so Discovery can be fast-tracked directly to PLAN.
func IsDetailedTaskPrompt(task string) bool {
	trimmed := strings.TrimSpace(task)
	if len(trimmed) < 220 {
		return false
	}
	signals := 0
	if len(detailedListItemRe.FindAllStringIndex(trimmed, -1)) >= 3 {
		signals++
	}
	if detailedFilePathRe.MatchString(trimmed) {
		signals++
	}
	if detailedVerifyRe.MatchString(trimmed) {
		signals++
	}
	return signals >= 2
}

var (
	errIterationFailed = errors.New("iteration failed")
	errWatchdogPause   = errors.New("watchdog pause")
)

func (e *Engine) repoContext() string {
	return e.repoContextForDir(e.Repo())
}

func (e *Engine) repoContextForDir(r RepoInfo) string {
	vp := e.VerifyPlan()
	var b strings.Builder
	b.WriteString("# REPO CONTEXT (from orbit)\n")
	fmt.Fprintf(&b, "- Working directory: %s\n", r.Cwd)
	if r.IsGit {
		fmt.Fprintf(&b, "- Git branch: %s\n", r.Branch)
		if r.IsWorktree {
			fmt.Fprintf(&b, "- Git worktree: %s (main repo: %s)\n", r.WorktreeName, r.MainRepo)
		}
	}
	fmt.Fprintf(&b, "- Detected stack: %s\n", vp.StackLabel())
	if cmds := vp.Commands(); cmds != "" {
		b.WriteString("- Local verification commands run automatically by orbit:\n")
		for ln := range strings.SplitSeq(cmds, "\n") {
			b.WriteString("  ")
			b.WriteString(ln)
			b.WriteByte('\n')
		}
	} else {
		b.WriteString("- No local verification commands detected.\n")
	}
	return b.String()
}

// Phase 1 — one interviewer turn based on the current transcript (loops if
// steering/follow-up messages were queued while the agent was running).
func (e *Engine) interview(ctx context.Context) error {
	for {
		s := e.session()
		if s == nil {
			return errors.New("no active session")
		}
		if len(s.Discovery) == 0 && strings.TrimSpace(s.Task) != "" {
			expanded := e.ExpandContextMentions(s.Task)
			e.update(func(s *Session) {
				if len(s.Discovery) == 0 && strings.TrimSpace(s.Task) != "" {
					s.Discovery = append(s.Discovery, Message{
						Role: "user",
						Text: expanded,
						At:   time.Now(),
					})
				}
			})
			s = e.session()
		}
		cfg := e.Config()
		model := cfg.HeavyModel
		chain := cfg.EffectiveHeavyChain()
		isFast := false
		if cfg.EconomyMode {
			model = cfg.FastModel
			chain = cfg.EffectiveFastChain()
			isFast = true
		}
		e.setPhase(PhaseDiscovery, "Phase 1 · DISCOVERY — interviewer · "+model)
		e.update(func(s *Session) { s.Status = StatusDiscovery })

		var last string
		if n := len(s.Discovery); n > 0 {
			last = s.Discovery[n-1].Text
		}
		bashCtx := e.consumeBashContexts()
		role := prompts.Interviewer
		if s.Goal != nil && s.Goal.Guided {
			role = prompts.GoalInterviewer
		}
		full := prompts.Compose(role, e.repoContext(),
			e.memorySection(),
			goalSection(s),
			"# USER TASK\n"+s.Task,
			bashCtx,
			transcriptSection(s, true))
		a := agentRun{
			role:    role,
			model:   model,
			chain:   chain,
			effort:  EffectiveEffort(cfg, role, isFast, 0, false),
			mode:    cfg.ReadOnlyMode,
			prompt:  full,
			timeout: 10 * time.Minute,
			log:     fmt.Sprintf("discovery-%02d.ndjson", len(s.Discovery)),
		}
		if s.ConvInterviewer != "" && len(s.Discovery) > 1 {
			a.conv = s.ConvInterviewer
			a.prompt = "User answer:\n\n" + last
			if bashCtx != "" {
				a.prompt = bashCtx + "\n\n" + a.prompt
			}
			a.fallback = full
		}
		res, err := e.runAgent(ctx, a)
		if err != nil {
			return err
		}
		ready := strings.Contains(res.Response, "STATUS: READY")
		e.update(func(s *Session) {
			s.ConvInterviewer = firstNonEmptyStr(res.ConversationID, s.ConvInterviewer)
			s.Discovery = append(s.Discovery, Message{Role: "assistant", Text: res.Response, At: time.Now()})
			_ = s.WriteDoc("DISCOVERY.md", s.Transcript())
		})
		if steers := e.drainSteering(); len(steers) > 0 {
			joined := strings.Join(steers, "\n\n")
			e.info(LInfo, "📌 Processing %d queued follow-up message(s)…", len(steers))
			e.update(func(s *Session) {
				s.Discovery = append(s.Discovery, Message{Role: "user", Text: joined, At: time.Now()})
			})
			continue
		}
		hint := "Answer the questions above (Enter to send), or type /done to generate PLAN."
		if ready {
			hint = "Context looks complete ✓ — type ok or /done to move to PLAN, or add more details."
		}
		e.awaitMode(AwaitDiscovery, hint)
		return nil
	}
}

func transcriptSection(s *Session, includeLast bool) string {
	msgs := s.Discovery
	if len(msgs) <= 1 {
		return ""
	}
	if !includeLast {
		msgs = msgs[:len(msgs)-1]
	}
	tmp := &Session{Discovery: msgs[1:]} // first message is the task itself
	t := tmp.Transcript()
	if t == "" {
		return ""
	}
	return "# DISCOVERY TRANSCRIPT SO FAR\n" + runner.TruncateMiddle(t, capTranscript)
}

// buildLocalSpec constructs SPEC.md deterministically (0 LLM tokens) from the
// verbatim user task, optional GOAL contract, and discovery clarifications so
// requirements are never lost to an extra summarization pass.
func buildLocalSpec(s *Session) string {
	var b strings.Builder
	b.WriteString("# SPEC\n\n## User Request (Verbatim)\n")
	b.WriteString(strings.TrimSpace(s.Task))
	b.WriteByte('\n')
	if s.Goal != nil {
		if gd := strings.TrimSpace(s.ReadDoc("GOAL.md")); gd != "" {
			b.WriteString("\n## Goal Contract\n")
			b.WriteString(runner.TruncateMiddle(gd, capSpec/2))
			b.WriteByte('\n')
		}
	}
	if t := transcriptSection(s, true); t != "" {
		b.WriteString("\n## Discovery Clarifications\n")
		b.WriteString(strings.TrimPrefix(t, "# DISCOVERY TRANSCRIPT SO FAR\n"))
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String()) + "\n"
}

func (e *Engine) writeSpec(_ context.Context) error {
	s := e.session()
	spec := buildLocalSpec(s)
	if err := s.WriteDoc("SPEC.md", spec); err != nil {
		return err
	}
	e.update(func(s *Session) {
		s.Phase = PhasePlan
		s.Status = StatusPlanning
	})
	s.AppendTimeline("SPEC written locally (%d bytes, 0 tokens)", len(spec))
	e.emit(DocsMsg{Goal: s.ReadDoc("GOAL.md"), Spec: spec, Plan: s.ReadDoc("PLAN.md")})
	e.info(LSuccess, "✓ SPEC.md assembled locally (0 tok) → %s/SPEC.md", s.Dir())
	return nil
}

// Phase 2 — planning (feedback != "" means revision).
func (e *Engine) planPhase(ctx context.Context, feedback string) error {
	s := e.session()
	cfg := e.Config()
	planModel := cfg.EffectivePlannerModel()
	title := "Phase 2 · PLAN — planner · " + planModel
	if feedback != "" {
		title = "Phase 2 · Revising PLAN — planner · " + planModel
	}
	e.setPhase(PhasePlan, title)
	e.update(func(s *Session) { s.Status = StatusPlanning })
	goalSec := goalSection(s)
	spec := s.ReadDoc("SPEC.md")
	prevPlan := s.ReadDoc("PLAN.md")

	conventions := LoadRepoConventionsForTask(e.Repo(), s.Task)
	guardrails := cfg.EffectiveGuardrails(e.Repo())
	guardSec := FormatGuardrailsPrompt(guardrails)
	memSec := e.memorySection()
	skillSec := e.skillsSection(s.Task, string(prompts.Planner))
	instSec := e.instinctsSection(s.Task)
	full := prompts.Compose(prompts.Planner, e.repoContext(), conventions, guardSec, memSec, skillSec, instSec,
		goalSec, "# SPEC.md\n"+runner.TruncateMiddle(spec, capSpec))
	if feedback != "" {
		full = prompts.Compose(prompts.Planner, e.repoContext(), conventions, guardSec, memSec, skillSec, instSec,
			goalSec,
			"# SPEC.md\n"+runner.TruncateMiddle(spec, capSpec),
			"# PREVIOUS PLAN\n"+runner.TruncateMiddle(prevPlan, capPlan),
			"# REVISION FEEDBACK FROM USER\n"+feedback+"\n\nRewrite the complete revised PLAN.")
	}
	a := agentRun{
		role:    prompts.Planner,
		model:   planModel,
		chain:   cfg.EffectivePlannerChain(),
		effort:  EffectiveEffort(cfg, prompts.Planner, false, 0, false),
		mode:    cfg.ReadOnlyMode,
		prompt:  full,
		timeout: 15 * time.Minute,
		log:     fmt.Sprintf("plan-%s.ndjson", time.Now().Format("150405")),
	}
	if feedback != "" && s.ConvPlanner != "" {
		a.conv = s.ConvPlanner
		a.prompt = "# REVISION FEEDBACK FROM USER\n" + feedback +
			"\n\nRevise the PLAN according to the feedback. Output ONLY the full PLAN document, first line `# PLAN`."
		a.fallback = full
	}
	res, err := e.runAgent(ctx, a)
	if err != nil {
		return err
	}
	plan := ExtractDoc(res.Response, "# PLAN")
	if err := s.WriteDoc("PLAN.md", plan); err != nil {
		return err
	}
	goalDoc := s.ReadDoc("GOAL.md")
	autoApprove := s.Goal != nil && s.Goal.AutoApprove && feedback == ""
	if violations := CheckPlanGuardrails(plan, guardrails); len(violations) > 0 {
		s.AppendTimeline("GUARDRAIL_PLAN violations=%d", len(violations))
		e.info(LWarn, "🛡 Safety Guardrail violation(s) detected in PLAN.md:\n  - %s", strings.Join(violations, "\n  - "))
		if autoApprove {
			autoApprove = false
			e.info(LWarn, "🛡 Auto-approve blocked due to Safety Guardrail warning — review or revise PLAN.md first.")
		}
	}
	e.update(func(s *Session) {
		s.ConvPlanner = firstNonEmptyStr(res.ConversationID, s.ConvPlanner)
		s.Phase = PhasePlan
		if autoApprove {
			s.Status = StatusRunning
			s.PauseReason = ""
		} else {
			s.Status = StatusAwaitApprov
		}
	})
	s.AppendTimeline("PLAN written (%d bytes) revision=%v", len(plan), feedback != "")
	e.emit(DocsMsg{Goal: goalDoc, Spec: spec, Plan: plan})
	e.info(LSuccess, "✓ PLAN.md saved → %s/PLAN.md", s.Dir())
	if autoApprove {
		s.AppendTimeline("PLAN AUTO-APPROVED (Goal Mode)")
		e.info(LSuccess, "🎯 Goal Auto-Approve enabled — starting CODE → VERIFY → REVIEW loop")
		return e.loop(ctx)
	}
	e.awaitMode(AwaitApproval, "")
	return nil
}

// Phases 3–5 — autonomous code → verify → review loop.
func (e *Engine) loop(ctx context.Context) error {
	first := true
	for {
		s := e.session()
		cfg := e.Config()
		iter := s.CompletedIter + 1
		if iter > s.MaxIter {
			e.finishMaxIter(ctx, s.MaxIter, cfg.MaxIter)
			return nil
		}
		if cfg.MaxSessionTokens > 0 && s.TotalTokens >= cfg.MaxSessionTokens {
			e.pauseTokenBudget(iter, s.TotalTokens, cfg.MaxSessionTokens)
			return nil
		}
		if !first {
			e.info(LDim, "⏱  pausing %s before iteration %d…", cfg.IterDelay(), iter)
			if err := e.sleepFunc(ctx, cfg.IterDelay()); err != nil {
				return err
			}
		}
		first = false
		e.update(func(s *Session) { s.CurrentIter = iter })

		if steers := e.drainSteering(); len(steers) > 0 {
			e.injectSteering(iter, steers)
			s = e.session()
		}

		// ---- Phase 3: coder (skipped when resuming straight into review)
		if s.ResumeAt != "review" {
			e.capturePreIterSnapshot(iter)
			if err := e.codeStep(ctx, iter); err != nil {
				if errors.Is(err, errIterationFailed) {
					continue
				}
				if errors.Is(err, errWatchdogPause) {
					return nil
				}
				return err
			}

			// ---- Post-Turn Git Guard (protected_paths enforcement)
			if repo := e.Repo(); repo.IsGit {
				guardrails := cfg.EffectiveGuardrails(repo)
				snapHash := e.snapshotHashForIter(iter)
				if _, violations := EnforcePostTurnGitGuard(repo.Root, snapHash, guardrails); len(violations) > 0 {
					e.RefreshRepo()
					if cur := e.session(); cur != nil {
						cur.AppendTimeline("GUARDRAIL_POST_CODE iter=%d violations=%d", iter, len(violations))
					}
					e.info(LError, "🛡 Post-Turn Git Guard triggered — auto-reverted protected file(s): %s", strings.Join(violations, ", "))
					guardStep := verifier.Step{Name: "safety-guardrail", Kind: "guardrail", Cmd: "protected_paths guard"}
					guardRes := verifier.StepResult{
						Step:     guardStep,
						ExitCode: 1,
						Output:   "Safety Guardrail violation: protected path(s) were modified and auto-reverted:\n- " + strings.Join(violations, "\n- ") + "\n\nNEVER modify protected_paths. Fix your changes without touching protected files.",
					}
					e.emit(VerifyStartMsg{Step: guardStep})
					e.emit(VerifyEndMsg{Result: guardRes})
					e.mu.Lock()
					e.verify = "FAIL"
					e.lastVerifyOut = guardRes.Output
					if e.sess != nil {
						e.sess.VerifyStatus = "FAIL"
						_ = e.sess.Save()
					}
					e.mu.Unlock()
					e.emitStatus()
					guardRep := verifier.Report{Results: []verifier.StepResult{guardRes}}
					if paused := e.handleVerifyFailure(iter, cfg, guardRep); paused {
						return nil
					}
					continue
				}
			}

			// ---- Lifecycle hook: post_code
			e.runLifecycleHook(ctx, HookPostCode, StatusRunning)
		}

		// ---- Phase 4, gate 1: local verifier (0 quota)
		e.setPhase(PhaseVerify, fmt.Sprintf("Phase 4 · Gate 1 — local verification · iteration %d/%d", iter, s.MaxIter))
		rep := e.runVerifier(ctx, fmt.Sprintf("iter-%02d-verify.log", iter))
		if rep.Canceled || ctx.Err() != nil {
			return context.Canceled
		}
		if !rep.Passed() {
			if paused := e.handleVerifyFailure(iter, cfg, rep); paused {
				return nil
			}
			continue
		}
		e.update(func(s *Session) {
			s.FastFails = 0
			s.LastErrHash = ""
			s.SameErrCount = 0
			s.ToolLoopCount = 0
			s.ResumeAt = "review"
		})

		// If user queued steering while coder/verifier was running, apply it
		// on the next iteration before asking reviewer for final approval.
		if steers := e.drainSteering(); len(steers) > 0 {
			e.injectSteering(iter+1, steers)
			e.update(func(s *Session) {
				s.CompletedIter = iter
				s.ResumeAt = ""
			})
			continue
		}

		// ---- Phase 4, gate 2: independent reviewer
		verdict, body, err := e.reviewStep(ctx, iter)
		if err != nil {
			return err
		}
		if verdict == VerdictApprove {
			var prRes *PRWorkflowResult
			if cfg.PRWorkflow.IsEnabled() {
				if repo := e.Repo(); repo.IsGit {
					e.mu.Lock()
					deps := e.prDeps
					e.mu.Unlock()
					if _, hasOrigin := HasOriginRemote(ctx, repo.Root, deps); hasOrigin {
						res, prErr := e.RunPRWorkflow(ctx, deps)
						if prErr != nil {
							if ctx.Err() != nil {
								return ctx.Err()
							}
							e.info(LWarn, "⚠ PR/MR workflow warning: %v", prErr)
						}
						if res.RemoteURL != "" || res.Error != "" {
							prRes = &res
						}
					}
				}
			}
			e.update(func(s *Session) {
				s.Verdict = VerdictApprove
				s.RecordAttempt(IterAttempt{
					Iter:    iter,
					Model:   cfg.HeavyModel,
					Outcome: "approve",
				})
				s.CompletedIter = iter
				s.Status = StatusSuccess
				s.ResumeAt = ""
				s.PauseReason = ""
			})
			e.success(ctx, iter, prRes)
			return nil
		}
		e.update(func(s *Session) {
			s.Verdict = verdict
			s.LastFailure = "review"
			s.LastFeedback = "Independent reviewer: VERDICT " + verdict + "\n\n" + runner.TruncateMiddle(body, capFeedback)
			s.RecordAttempt(IterAttempt{
				Iter:    iter,
				Model:   cfg.HeavyModel,
				Outcome: "review_reject",
				Summary: SummarizeFailure(body, 120),
			})
			s.CompletedIter = iter
			s.ResumeAt = ""
		})
		e.info(LWarn, "↺ Reviewer: %s — findings sent back to coder.", verdict)
	}
}

func (e *Engine) finishMaxIter(ctx context.Context, maxIter, nextExtra int) {
	e.update(func(s *Session) { s.Status = StatusMaxIter; s.PauseReason = "MAX_ITER reached" })
	e.displayPhase(PhaseIdle)
	e.info(LError, "✗ MAX_ITER (%d) reached without APPROVE. Check /diff. /resume adds %d more iterations.", maxIter, nextExtra)
	stat := GitDiffStat(e.Repo().Cwd)
	effMD := FormatEfficiencyMarkdown(e.SessionEfficiencyReport(), e.SessionTelemetrySnapshot())
	summary := fmt.Sprintf("## ⚠ MAX_ITER (%d) reached without APPROVE\n\n### git diff --stat\n```\n%s\n```\n\n%s",
		maxIter, stat, effMD)
	if s := e.session(); s != nil {
		_ = s.WriteDoc("SUMMARY.md", summary)
		e.updateSessionMemory(ctx, s)
		e.distillSessionInstincts(ctx, s)
	}
	e.emit(MarkdownMsg{Body: summary})
	e.runLifecycleHook(e.root, HookOnFail, StatusMaxIter)
	e.awaitMode(AwaitIdle, "")
}

func (e *Engine) emitPausedSummary(kind, reason string) {
	stat := GitDiffStat(e.Repo().Cwd)
	effMD := FormatEfficiencyMarkdown(e.SessionEfficiencyReport(), e.SessionTelemetrySnapshot())
	summary := fmt.Sprintf("## ⏸ PAUSED — %s\n\n- **Reason:** %s\n\n### git diff --stat\n```\n%s\n```\n\n%s",
		kind, reason, stat, effMD)
	if s := e.session(); s != nil {
		_ = s.WriteDoc("SUMMARY.md", summary)
	}
	e.emit(MarkdownMsg{Body: summary})
}

func (e *Engine) pauseTokenBudget(iter, used, budget int) {
	e.update(func(s *Session) {
		if s.Phase != PhaseCode && s.Phase != PhaseVerify && s.Phase != PhaseReview {
			s.Phase = PhaseCode
		}
	})
	reason := fmt.Sprintf("session token budget reached (%d / %d tokens) before iteration %d", used, budget, iter)
	e.pause(StatusPaused, reason)
	e.info(LWarn, "⏸ Token budget reached (%d / %d tokens) before iteration %d — loop PAUSED. Raise or clear with /budget <tokens|off>, then /resume.", used, budget, iter)
	e.emitPausedSummary("token budget", reason)
	e.runLifecycleHook(e.root, HookOnFail, StatusPaused)
	e.awaitMode(AwaitIdle, "")
}

func (e *Engine) snapshotHashForIter(iter int) string {
	s := e.session()
	if s == nil {
		return ""
	}
	for i := len(s.Snapshots) - 1; i >= 0; i-- {
		if s.Snapshots[i].Iter == iter {
			return s.Snapshots[i].Hash
		}
	}
	return ""
}

func (e *Engine) capturePreIterSnapshot(iter int) {
	repo := e.Repo()
	if !repo.IsGit {
		return
	}
	hash, err := CreateGitSnapshot(repo.Root, iter)
	if err != nil || hash == "" {
		return
	}
	stat := GitDiffStat(repo.Cwd)
	e.update(func(s *Session) {
		s.RecordSnapshot(SnapshotMeta{
			Iter:      iter,
			Hash:      hash,
			DiffStat:  stat,
			CreatedAt: time.Now(),
		})
		s.AppendTimeline("SNAPSHOT iter=%d hash=%s", iter, short(hash))
	})
}

func (e *Engine) handleVerifyFailure(iter int, cfg Config, rep verifier.Report) bool {
	log := e.compressIfEnabled("verify", rep.FailureLog(capFeedback))
	errHash := HashErrorLog(log)
	fastChain := cfg.EffectiveFastChain()
	var sameCount int
	e.update(func(s *Session) {
		s.LastFailure = "verify"
		s.LastFeedback = "Local verifier FAILED:\n\n" + log
		if slices.Contains(fastChain, s.LastModel) {
			s.FastFails++
		}
		if errHash != "" && errHash == s.LastErrHash {
			s.SameErrCount++
		} else {
			s.LastErrHash = errHash
			s.SameErrCount = 1
		}
		sameCount = s.SameErrCount
		s.RecordAttempt(IterAttempt{
			Iter:    iter,
			Model:   s.LastModel,
			Outcome: "verify_fail",
			Summary: SummarizeFailure(log, 120),
			ErrHash: errHash,
		})
		s.CompletedIter = iter
		s.ResumeAt = ""
		s.Verdict = "-"
	})
	e.info(LError, "✗ Gate 1 FAIL — skipping reviewer, sending error log to coder.")

	if sameCount >= 3 {
		reason := fmt.Sprintf("watchdog: identical verifier error %dx (%s) — needs user guidance", sameCount, errHash)
		e.pause(StatusPaused, reason)
		e.info(LError, "🛑 WATCHDOG: Identical verifier error %dx in a row (hash %s). Loop PAUSED — provide guidance or /rewind then /resume.", sameCount, errHash)
		e.emitPausedSummary("watchdog", reason)
		e.runLifecycleHook(e.root, HookOnFail, StatusPaused)
		e.awaitMode(AwaitIdle, "")
		return true
	}
	if sameCount == 2 {
		e.update(func(s *Session) {
			s.FastFails = 2
			s.ForceReset = true
			s.CompactionNote = fmt.Sprintf("WATCHDOG: Identical verifier error 2x in a row (hash %s). Previous approach FAILED — must change strategy!", errHash)
			s.AppendTimeline("WATCHDOG_ESCALATE iter=%d hash=%s", iter, errHash)
		})
		e.info(LWarn, "⚠ WATCHDOG: Identical verifier error 2x (hash %s) — structured compaction + escalating to strongest model!", errHash)
	}
	return false
}

func (e *Engine) injectSteering(iter int, steers []string) {
	if len(steers) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("## USER STEERING INSTRUCTIONS (MUST FOLLOW)\n")
	for _, st := range steers {
		b.WriteString("- ")
		b.WriteString(strings.TrimSpace(st))
		b.WriteByte('\n')
	}
	block := strings.TrimSpace(b.String())
	e.info(LInfo, "📌 Injecting %d steering instruction(s) into iteration %d…", len(steers), iter)
	e.update(func(s *Session) {
		s.ResumeAt = ""
		if strings.TrimSpace(s.LastFeedback) == "" {
			s.LastFeedback = block
		} else {
			s.LastFeedback = block + "\n\n" + s.LastFeedback
		}
		if s.LastFailure == "" {
			s.LastFailure = "steer"
		}
		s.AppendTimeline("STEER_INJECT iter=%d count=%d", iter, len(steers))
	})
}

func (e *Engine) codeStep(ctx context.Context, iter int) error {
	s := e.session()
	cfg := e.Config()
	if cfg.AutoCompactPct > 0 && iter > 1 {
		if snap := e.Snapshot(); snap.ContextPct >= cfg.AutoCompactPct && !s.ForceReset {
			cwd := e.Repo().Cwd
			e.update(func(s *Session) {
				s.ForceReset = true
				s.ConvCoder = ""
				s.CompactionNote = fmt.Sprintf("Auto-compact triggered at iteration %d (context %d%% ≥ %d%%)", iter, snap.ContextPct, cfg.AutoCompactPct)
				_ = s.WriteDoc("COMPACT.md", BuildCompactionHandoff(s, cwd))
				s.AppendTimeline("AUTO_COMPACT iter=%d ctx=%d%%", iter, snap.ContextPct)
			})
			e.info(LWarn, "🗜️ Auto-compact triggered (context %d%% ≥ %d%%) — resetting conversation with structured handoff.", snap.ContextPct, cfg.AutoCompactPct)
			s = e.session()
		}
	}
	model, reason, isFast := PickModelForConfig(s, cfg)
	fresh := NeedsFreshConversation(s, iter, cfg.ResetEvery)
	note := reason
	if fresh && iter > 1 {
		note += " · conversation reset (condensed context)"
	}
	e.setPhase(PhaseCode, fmt.Sprintf("Phase 3 · CODE — coder · iteration %d/%d · %s", iter, s.MaxIter, model))
	e.info(LDim, "model: %s (%s)", model, note)

	spec := runner.TruncateMiddle(s.ReadDoc("SPEC.md"), capSpec)
	plan := runner.TruncateMiddle(s.ReadDoc("PLAN.md"), capPlan)
	goalSec := goalSection(s)
	origTaskSec := originalTaskSection(s)
	specSec := specExtraSection(spec)
	conventions := LoadRepoConventionsForTask(e.Repo(), s.Task)
	guardSec := FormatGuardrailsPrompt(cfg.EffectiveGuardrails(e.Repo()))
	condensed := e.condensedCoderPrompt(s, iter, spec, plan, "")
	var prompt, conv string
	switch {
	case iter == 1 && (s.LastFailure == "" || s.LastFailure == "steer"):
		extra := ""
		if s.LastFeedback != "" {
			extra = "\n\n" + s.LastFeedback
		}
		prompt = prompts.Compose(prompts.Coder, e.repoContext(), conventions, guardSec,
			e.memorySection(),
			e.skillsSection(s.Task, string(prompts.Coder)),
			e.instinctsSection(s.Task),
			e.pinnedFilesSection(),
			e.consumeBashContexts(),
			goalSec,
			origTaskSec,
			specSec,
			"# PLAN.md (APPROVED)\n"+plan,
			fmt.Sprintf("# INSTRUCTIONS\nIteration %d/%d. Implement 100%% of the ORIGINAL USER REQUEST and approved PLAN now, including unit tests.%s", iter, s.MaxIter, extra))
	case fresh:
		prompt = e.condensedCoderPrompt(s, iter, spec, plan, e.consumeBashContexts())
	default:
		conv = s.ConvCoder
		bashSec := ""
		if bc := e.consumeBashContexts(); bc != "" {
			bashSec = bc + "\n\n"
		}
		prompt = fmt.Sprintf("%s# FEEDBACK — iteration %d/%d\n\n%s\n\nFix all issues above precisely without breaking existing behavior. Do not commit.",
			bashSec, iter, s.MaxIter, s.LastFeedback)
	}
	chain := cfg.EffectiveHeavyChain()
	if isFast {
		chain = cfg.EffectiveFastChain()
	}
	if cm := strings.TrimSpace(cfg.CoderModel); cm != "" && model == cm {
		chain = buildModelChain(cm, chain)
	}
	isEscalated := !isFast && (s.FastFails >= 2 || s.LastFailure == "review" || s.LastFailure == "coder_error")
	res, err := e.runAgent(ctx, agentRun{
		role:     prompts.Coder,
		model:    model,
		chain:    chain,
		effort:   EffectiveEffort(cfg, prompts.Coder, isFast, s.FastFails, isEscalated),
		mode:     cfg.CoderMode,
		prompt:   prompt,
		conv:     conv,
		fallback: condensed,
		timeout:  cfg.PrintTimeoutDuration(),
		log:      fmt.Sprintf("iter-%02d-coder.ndjson", iter),
		note:     note,
	})
	if err != nil {
		return e.handleCoderFailure(ctx, iter, model, err)
	}
	usedModel := firstNonEmptyStr(res.Model, model)
	e.update(func(s *Session) {
		if fresh || s.ConvCoder == "" {
			s.CoderConvIter = iter
		}
		s.ConvCoder = firstNonEmptyStr(res.ConversationID, s.ConvCoder)
		s.ForceReset = false
		s.LastModel = usedModel
		if !isFast {
			s.FastFails = 0 // heavy run resets the fast-failure streak
		}
	})
	_ = os.WriteFile(s.LogPath(fmt.Sprintf("iter-%02d-coder.md", iter)), []byte(res.Response), 0o644)
	return nil
}

func (e *Engine) handleCoderFailure(ctx context.Context, iter int, model string, err error) error {
	if errors.Is(err, ErrRateLimited) || IsFailFastError(err) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, ErrToolLoop) {
		var loops int
		e.update(func(s *Session) {
			s.ToolLoopCount++
			loops = s.ToolLoopCount
			s.LastFailure = "coder_error"
			s.LastFeedback = err.Error() + "\nStop repeating tool calls and change your approach!"
			s.CompactionNote = "WATCHDOG: " + err.Error() + " — previous approach got stuck in a tool-call loop."
			s.RecordAttempt(IterAttempt{
				Iter:    iter,
				Model:   model,
				Outcome: "watchdog_stuck",
				Summary: SummarizeFailure(err.Error(), 120),
			})
			s.CompletedIter = iter
			s.ForceReset = true
			s.FastFails = 2
			s.LastModel = model
			s.AppendTimeline("WATCHDOG_TOOL_LOOP iter=%d count=%d", iter, loops)
		})
		if loops >= 2 {
			reason := "watchdog: repeated tool loop 2x — needs user guidance"
			e.pause(StatusPaused, reason)
			e.info(LError, "🛑 WATCHDOG: Repeated tool-call loop detected %dx. Loop PAUSED — provide guidance or /rewind then /resume.", loops)
			e.emitPausedSummary("watchdog", reason)
			e.runLifecycleHook(e.root, HookOnFail, StatusPaused)
			e.awaitMode(AwaitIdle, "")
			return errWatchdogPause
		}
		e.info(LWarn, "⚠ WATCHDOG: %v — structured context reset & escalating to strongest model.", err)
		return errIterationFailed
	}
	e.info(LError, "✗ coder error: %v", err)
	e.update(func(s *Session) {
		s.LastFailure = "coder_error"
		s.LastFeedback = "Previous coder run failed/interrupted: " + err.Error() + "\nInspect the working tree state (git diff) and continue implementation."
		s.RecordAttempt(IterAttempt{
			Iter:    iter,
			Model:   model,
			Outcome: "coder_error",
			Summary: SummarizeFailure(err.Error(), 120),
		})
		s.CompletedIter = iter
		s.ForceReset = true
		s.LastModel = model
	})
	return errIterationFailed
}

func originalTaskSection(s *Session) string {
	if s == nil || strings.TrimSpace(s.Task) == "" {
		return ""
	}
	return "# ORIGINAL USER REQUEST (VERBATIM — MUST SATISFY 100%)\n" + runner.TruncateMiddle(strings.TrimSpace(s.Task), capOrigTask)
}

func specExtraSection(spec string) string {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return ""
	}
	// If SPEC.md was assembled locally without extra discovery clarifications,
	// avoid duplicating the exact same verbatim user request already sent above.
	if strings.Contains(trimmed, "## User Request (Verbatim)") && !strings.Contains(trimmed, "## Discovery Clarifications") {
		return ""
	}
	return "# SPEC.md\n" + trimmed
}

func (e *Engine) condensedCoderPrompt(s *Session, iter int, spec, plan, bashCtx string) string {
	handoff := BuildCompactionHandoff(s, e.Repo().Cwd)
	guardSec := FormatGuardrailsPrompt(e.Config().EffectiveGuardrails(e.Repo()))
	if iter > 1 {
		spec = runner.TruncateMiddle(spec, capSpec/2)
	}
	return prompts.Compose(prompts.Coder, e.repoContext(), LoadRepoConventionsForTask(e.Repo(), s.Task), guardSec,
		e.memorySection(),
		e.skillsSection(s.Task, string(prompts.Coder)),
		e.instinctsSection(s.Task),
		e.pinnedFilesSection(),
		bashCtx,
		goalSection(s),
		originalTaskSection(s),
		specExtraSection(spec),
		"# PLAN.md (APPROVED)\n"+plan,
		fmt.Sprintf("# CURRENT STATUS (COMPACTION HANDOFF — iteration %d/%d)\n%s", iter, s.MaxIter, handoff),
		"# INSTRUCTIONS\nContinue from the current working tree without repeating failed approaches above, fix the latest feedback, and satisfy 100% of the ORIGINAL USER REQUEST and PLAN. Do not commit.")
}

func (e *Engine) reviewStep(ctx context.Context, iter int) (string, string, error) {
	s := e.session()
	cfg := e.Config()
	repo := e.Repo()
	rawDiff := GitDiff(repo.Cwd)
	diffHeader := "# GIT DIFF (working tree vs HEAD)\n"
	var diffBody string
	diffNote := ""
	if iter > 1 && repo.IsGit {
		fullComp := rawDiff
		fullSaved := 0
		if cfg.TokenCompress && rawDiff != "" {
			fullComp, fullSaved = CompressDiff(rawDiff)
		}
		if len(fullComp) > capDiff {
			if snapHash := e.snapshotHashForIter(iter); snapHash != "" {
				if rawDelta := GitDiffFromSnapshot(repo.Cwd, snapHash); strings.TrimSpace(rawDelta) != "" {
					diffHeader = fmt.Sprintf("# GIT DIFF (iteration %d delta vs pre-iter snapshot)\n", iter)
					if stat := strings.TrimSpace(GitDiffStat(repo.Cwd)); stat != "" {
						diffHeader += "```text\n" + stat + "\n```\n"
					}
					diffBody = e.compressDiffIfEnabled(rawDelta)
				}
			}
		}
		if diffBody == "" {
			diffBody = fullComp
			if fullSaved > 0 {
				e.recordRTKSavings(fullSaved)
			}
		}
	} else {
		diffBody = e.compressDiffIfEnabled(rawDiff)
	}
	if len(diffBody) > capDiff {
		diffNote = "\n(diff truncated — run `git diff` directly for the full output)"
	}

	revModel := cfg.HeavyModel
	revChain := cfg.EffectiveHeavyChain()
	revIsFast := false
	if cfg.EconomyMode && iter == 1 && len(diffBody) < 6000 {
		revModel = cfg.FastModel
		revChain = cfg.EffectiveFastChain()
		revIsFast = true
	}
	e.setPhase(PhaseReview, fmt.Sprintf("Phase 4 · Gate 2 — independent reviewer · %s", revModel))

	goalSec := goalSection(s)
	guardSec := FormatGuardrailsPrompt(cfg.EffectiveGuardrails(repo))
	specDoc := runner.TruncateMiddle(s.ReadDoc("SPEC.md"), capSpec)
	prompt := prompts.Compose(prompts.Reviewer, e.repoContext(), LoadRepoConventionsForTask(repo, s.Task), guardSec,
		e.skillsSection(s.Task, string(prompts.Reviewer)),
		e.instinctsSection(s.Task),
		e.pinnedFilesSection(),
		goalSec,
		originalTaskSection(s),
		specExtraSection(specDoc),
		"# PLAN.md\n"+runner.TruncateMiddle(s.ReadDoc("PLAN.md"), capPlan),
		"# GATE 1 RESULT (local verifier): PASS",
		diffHeader+"```diff\n"+runner.TruncateMiddle(diffBody, capDiff)+"\n```"+diffNote,
		sectionIf("# NEW FILES (untracked)\n", UntrackedContents(repo.Cwd, capUntracked)),
	)
	a := agentRun{
		role:    prompts.Reviewer,
		model:   revModel,
		chain:   revChain,
		effort:  EffectiveEffort(cfg, prompts.Reviewer, revIsFast, 0, false),
		mode:    cfg.ReadOnlyMode,
		prompt:  prompt,
		timeout: 15 * time.Minute,
		log:     fmt.Sprintf("iter-%02d-review.ndjson", iter),
	}
	var res runner.Result
	var err error
	var verdict, body string
	for attempt := 1; attempt <= 2; attempt++ {
		res, err = e.runAgent(ctx, a)
		if err != nil {
			if errors.Is(err, ErrRateLimited) || IsFailFastError(err) || ctx.Err() != nil {
				break
			}
			e.info(LWarn, "reviewer error (attempt %d): %v", attempt, err)
			continue
		}
		verdict, body = ParseVerdict(res.Response)
		if verdict != VerdictUnknown || attempt == 2 {
			break
		}
		e.info(LWarn, "Reviewer did not emit a VERDICT line (attempt 1) — retrying once with format reminder.")
		a.prompt = prompt + "\n\n# FORMAT REMINDER\nYour previous reply omitted the required first line. Start your reply with exactly `VERDICT: APPROVE` or `VERDICT: REQUEST_CHANGES`."
	}
	if err != nil {
		return "", "", err
	}
	_ = os.WriteFile(s.LogPath(fmt.Sprintf("iter-%02d-review.md", iter)), []byte(res.Response), 0o644)
	if verdict == VerdictUnknown {
		e.info(LWarn, "Reviewer did not emit a VERDICT line — treating as REQUEST_CHANGES.")
		verdict = VerdictRequestChanges
		body = "Reviewer did not follow the VERDICT format. Reviewer output:\n" + body
	}
	s.AppendTimeline("REVIEW iter=%d verdict=%s", iter, verdict)
	return verdict, body, nil
}

func (e *Engine) runVerifier(ctx context.Context, logName string) verifier.Report {
	// Lifecycle hook: pre_verify (non-zero exit fails verification immediately)
	if hr := e.runLifecycleHook(ctx, HookPreVerify, StatusRunning); hr != nil && !hr.OK() {
		st := verifier.Step{Name: "hook:pre_verify", Kind: "hook", Cmd: hr.Cmd}
		sr := verifier.StepResult{
			Step:     st,
			ExitCode: hr.ExitCode,
			Output:   hr.Output,
			Duration: hr.Duration,
			Err:      hr.Err,
		}
		if sr.ExitCode == 0 {
			sr.ExitCode = 1
		}
		e.emit(VerifyStartMsg{Step: st})
		e.emit(VerifyEndMsg{Result: sr})
		rep := verifier.Report{Results: []verifier.StepResult{sr}}
		e.mu.Lock()
		e.verify = "FAIL"
		e.lastVerifyOut = rep.FailureLog(capFeedback)
		e.lastVerifySummary = fmt.Sprintf("- `hook:pre_verify` (`%s`): FAIL (exit %d)", hr.Cmd, sr.ExitCode)
		if e.sess != nil {
			e.sess.VerifyStatus = "FAIL"
			_ = e.sess.Save()
		}
		e.mu.Unlock()
		e.emitStatus()
		return rep
	}

	var logF *os.File
	if s := e.session(); s != nil {
		if f, err := os.OpenFile(s.LogPath(logName), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644); err == nil {
			logF = f
		}
	}
	vp := e.activeVerifyPlan()
	if len(vp.Steps) == 0 {
		if vp.StackLabel() == "goal-skip" {
			e.info(LDim, "Local verification skipped by Goal contract — Gate 1 treated as PASS.")
		} else {
			e.info(LWarn, "No verification commands detected (set ORBIT_VERIFY to override) — Gate 1 treated as PASS.")
		}
	}
	hooks := verifier.Hooks{
		OnStepStart: func(st verifier.Step) { e.emit(VerifyStartMsg{Step: st}) },
		OnLine:      func(st verifier.Step, l string) { e.emit(VerifyLineMsg{Step: st, Line: l}) },
		OnStepEnd:   func(r verifier.StepResult) { e.emit(VerifyEndMsg{Result: r}) },
	}
	var rep verifier.Report
	if logF != nil {
		rep = verifier.Run(ctx, e.Repo().Cwd, vp, hooks, logF)
		if cerr := logF.Close(); cerr != nil {
			e.info(LWarn, "failed to close verification log %s: %v", logName, cerr)
		}
	} else {
		rep = verifier.Run(ctx, e.Repo().Cwd, vp, hooks, nil)
	}
	status := "PASS"
	switch {
	case rep.Canceled:
		status = "-"
	case rep.Skipped:
		status = "SKIP"
	case !rep.Passed():
		status = "FAIL"
	}
	var stepLines []string
	for _, r := range rep.Results {
		resTag := "PASS"
		if !r.OK() {
			resTag = "FAIL"
		}
		stepLines = append(stepLines, fmt.Sprintf("- `%s` (`%s`): %s (exit %d, %s)",
			r.Step.Name, r.Step.Cmd, resTag, r.ExitCode, r.Duration.Round(time.Millisecond)))
	}
	if len(stepLines) == 0 {
		stepLines = append(stepLines, "- Gate 1: PASS (no verification commands detected)")
	}
	verifySummary := strings.Join(stepLines, "\n")

	e.mu.Lock()
	e.verify = status
	e.lastVerifyOut = rep.FailureLog(capFeedback)
	e.lastVerifySummary = verifySummary
	if e.lastVerifyOut == "" && status == "PASS" {
		e.lastVerifyOut = "Gate 1 PASS (all verification commands passed)"
	}
	if e.sess != nil {
		e.sess.VerifyStatus = status
		_ = e.sess.Save()
	}
	e.mu.Unlock()
	e.emitStatus()
	if status == "PASS" {
		e.info(LSuccess, "✓ Gate 1 PASS")
	}
	return rep
}

func (e *Engine) success(ctx context.Context, iter int, prRes *PRWorkflowResult) {
	s := e.session()
	if s != nil {
		if goalDoc := s.ReadDoc("GOAL.md"); strings.Contains(goalDoc, "- [ ] ") {
			checked := strings.ReplaceAll(goalDoc, "- [ ] ", "- [x] ")
			if err := s.WriteDoc("GOAL.md", checked); err == nil {
				e.emit(DocsMsg{Goal: checked, Spec: s.ReadDoc("SPEC.md"), Plan: s.ReadDoc("PLAN.md")})
			}
		}
	}
	e.RefreshRepo()
	stat := GitDiffStat(e.Repo().Cwd)
	e.displayPhase(PhaseIdle)
	dur := time.Since(s.CreatedAt).Round(time.Second)
	effMD := FormatEfficiencyMarkdown(e.SessionEfficiencyReport(), e.SessionTelemetrySnapshot())
	footer := "> Changes are **not committed**. Inspect with `/diff`, then commit manually when ready.\n> Type a follow-up instruction or a new task below."
	if prRes != nil {
		footer = formatPRSummarySection(*prRes)
	}
	summary := fmt.Sprintf(`## ✅ DONE — loop succeeded

| | |
|---|---|
| Task | %s |
| Iterations | %d/%d |
| Gate 1 (local) | PASS |
| Reviewer | VERDICT: APPROVE |
| Session duration | %s |
| Tokens | %d |

### git diff --stat
`+"```"+`
%s
`+"```"+`

%s

%s`,
		oneLineStr(s.Task, 80), iter, s.MaxIter, dur, s.TotalTokens, stat, effMD, footer)
	_ = s.WriteDoc("SUMMARY.md", summary)
	s.AppendTimeline("SUCCESS iter=%d", iter)
	e.updateSessionMemory(ctx, s)
	e.distillSessionInstincts(ctx, s)
	e.runLifecycleHook(e.root, HookOnDone, StatusSuccess)
	e.emit(MarkdownMsg{Body: summary})
	e.awaitMode(AwaitIdle, "")
}

func formatPRSummarySection(res PRWorkflowResult) string {
	var b strings.Builder
	b.WriteString("### Git + PR/MR Workflow\n\n")
	if res.TopicBranch != "" {
		fmt.Fprintf(&b, "- **Branch:** `%s` → `%s`\n", res.TopicBranch, res.BaseBranch)
	}
	if res.Fallback {
		b.WriteString("- **Status:** CLI unavailable/unauthenticated — branch pushed, manual PR/MR needed.\n")
		if res.Title != "" {
			fmt.Fprintf(&b, "- **Title:** `%s`\n", res.Title)
		}
		if res.Description != "" {
			b.WriteString("\n" + res.Description + "\n")
		}
	} else if res.PRURL != "" {
		fmt.Fprintf(&b, "- **PR/MR:** %s\n", res.PRURL)
		fmt.Fprintf(&b, "- **CI:** %s · **LGTM posted:** %v · **Telegram:** %v\n", res.CIStatus, res.LGTMPosted, res.TelegramSent)
	}
	if res.Error != "" {
		fmt.Fprintf(&b, "- **Warning:** %s\n", res.Error)
	}
	return strings.TrimSpace(b.String())
}

func sectionIf(header, body string) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return header + body
}

func firstNonEmptyStr(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func oneLineStr(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > max {
		return string([]rune(s)[:max-1]) + "…"
	}
	return s
}

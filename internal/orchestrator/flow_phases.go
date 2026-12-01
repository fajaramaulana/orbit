package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"orbit/internal/prompts"
	"orbit/internal/runner"
	"orbit/internal/verifier"
)

const (
	capSpec      = 24 * 1024
	capPlan      = 24 * 1024
	capDiff      = 56 * 1024
	capUntracked = 16 * 1024
	capFeedback  = 12 * 1024
)

var (
	errIterationFailed = errors.New("iteration failed")
	errWatchdogPause   = errors.New("watchdog pause")
)

func (e *Engine) repoContext() string {
	r := e.Repo()
	vp := e.VerifyPlan()
	var b strings.Builder
	b.WriteString("# KONTEKS REPO (dari orbit)\n")
	fmt.Fprintf(&b, "- Working directory: %s\n", r.Cwd)
	if r.IsGit {
		fmt.Fprintf(&b, "- Git branch: %s\n", r.Branch)
		if r.IsWorktree {
			fmt.Fprintf(&b, "- Git worktree: %s (main repo: %s)\n", r.WorktreeName, r.MainRepo)
		}
	}
	fmt.Fprintf(&b, "- Stack terdeteksi: %s\n", vp.StackLabel())
	if cmds := vp.Commands(); cmds != "" {
		b.WriteString("- Verifikasi lokal yang dijalankan otomatis oleh orbit:\n")
		for ln := range strings.SplitSeq(cmds, "\n") {
			b.WriteString("  ")
			b.WriteString(ln)
			b.WriteByte('\n')
		}
	} else {
		b.WriteString("- Tidak ada perintah verifikasi terdeteksi.\n")
	}
	return b.String()
}

// Phase 1 — one interviewer turn based on the current transcript (loops if
// steering/follow-up messages were queued while the agent was running).
func (e *Engine) interview(ctx context.Context) error {
	for {
		s := e.session()
		cfg := e.Config()
		e.setPhase(PhaseDiscovery, "Fase 1 · DISCOVERY — interviewer · "+cfg.HeavyModel)
		e.update(func(s *Session) { s.Status = StatusDiscovery })

		last := s.Discovery[len(s.Discovery)-1].Text
		bashCtx := e.consumeBashContexts()
		role := prompts.Interviewer
		if s.Goal != nil && s.Goal.Guided {
			role = prompts.GoalInterviewer
		}
		full := prompts.Compose(role, e.repoContext(),
			goalSection(s),
			"# TASK DARI USER\n"+s.Task,
			bashCtx,
			transcriptSection(s, true))
		a := agentRun{
			role:    role,
			model:   cfg.HeavyModel,
			chain:   cfg.EffectiveHeavyChain(),
			mode:    cfg.ReadOnlyMode,
			prompt:  full,
			timeout: 10 * time.Minute,
			log:     fmt.Sprintf("discovery-%02d.ndjson", len(s.Discovery)),
		}
		if s.ConvInterviewer != "" && len(s.Discovery) > 1 {
			a.conv = s.ConvInterviewer
			a.prompt = "Jawaban user:\n\n" + last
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
			e.info(LInfo, "📌 Memproses %d follow-up dari antrean…", len(steers))
			e.update(func(s *Session) {
				s.Discovery = append(s.Discovery, Message{Role: "user", Text: joined, At: time.Now()})
			})
			continue
		}
		hint := "Jawab pertanyaan di atas (Enter kirim), atau ketik /done untuk menyusun PLAN."
		if ready {
			hint = "Konteks dinilai cukup ✓ — ketik /done untuk lanjut ke PLAN, atau tambahkan detail."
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
	return "# TRANSKRIP DISCOVERY SEJAUH INI\n" + runner.TruncateMiddle(t, 40*1024)
}

func (e *Engine) writeSpec(ctx context.Context) error {
	s := e.session()
	cfg := e.Config()
	e.setPhase(PhaseDiscovery, "Fase 1 · Menyusun SPEC.md — interviewer · "+cfg.HeavyModel)
	full := prompts.Compose(prompts.Interviewer, e.repoContext(), goalSection(s), "# TASK DARI USER\n"+s.Task,
		transcriptSection(s, true), prompts.Get(prompts.SpecRequest))
	a := agentRun{role: prompts.Interviewer, model: cfg.HeavyModel, chain: cfg.EffectiveHeavyChain(), mode: cfg.ReadOnlyMode,
		prompt: full, timeout: 10 * time.Minute, log: "spec.ndjson"}
	if s.ConvInterviewer != "" {
		a.conv, a.prompt, a.fallback = s.ConvInterviewer, prompts.Get(prompts.SpecRequest), full
	}
	res, err := e.runAgent(ctx, a)
	if err != nil {
		return err
	}
	spec := ExtractDoc(res.Response, "# SPEC")
	if err := s.WriteDoc("SPEC.md", spec); err != nil {
		return err
	}
	e.update(func(s *Session) {
		s.Phase = PhasePlan
		s.Status = StatusPlanning
	})
	s.AppendTimeline("SPEC written (%d bytes)", len(spec))
	e.emit(DocsMsg{Goal: s.ReadDoc("GOAL.md"), Spec: spec, Plan: s.ReadDoc("PLAN.md")})
	e.info(LSuccess, "✓ SPEC.md tersimpan → %s/SPEC.md", s.Dir())
	return nil
}

// Phase 2 — planning (feedback != "" means revision).
func (e *Engine) planPhase(ctx context.Context, feedback string) error {
	s := e.session()
	cfg := e.Config()
	title := "Fase 2 · PLAN — planner · " + cfg.HeavyModel
	if feedback != "" {
		title = "Fase 2 · Revisi PLAN — planner · " + cfg.HeavyModel
	}
	e.setPhase(PhasePlan, title)
	e.update(func(s *Session) { s.Status = StatusPlanning })
	goalSec := goalSection(s)
	spec := s.ReadDoc("SPEC.md")
	prevPlan := s.ReadDoc("PLAN.md")

	conventions := LoadRepoConventions(e.Repo())
	full := prompts.Compose(prompts.Planner, e.repoContext(), conventions,
		goalSec, "# SPEC.md\n"+runner.TruncateMiddle(spec, capSpec))
	if feedback != "" {
		full = prompts.Compose(prompts.Planner, e.repoContext(), conventions,
			goalSec,
			"# SPEC.md\n"+runner.TruncateMiddle(spec, capSpec),
			"# PLAN SEBELUMNYA\n"+runner.TruncateMiddle(prevPlan, capPlan),
			"# FEEDBACK REVISI DARI USER\n"+feedback+"\n\nTulis ulang PLAN lengkap yang sudah direvisi.")
	}
	a := agentRun{role: prompts.Planner, model: cfg.HeavyModel, chain: cfg.EffectiveHeavyChain(), mode: cfg.ReadOnlyMode,
		prompt: full, timeout: 15 * time.Minute, log: fmt.Sprintf("plan-%s.ndjson", time.Now().Format("150405"))}
	if feedback != "" && s.ConvPlanner != "" {
		a.conv = s.ConvPlanner
		a.prompt = "# FEEDBACK REVISI DARI USER\n" + feedback +
			"\n\nRevisi PLAN sesuai feedback. Output HANYA dokumen PLAN lengkap, baris pertama `# PLAN`."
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
	e.info(LSuccess, "✓ PLAN.md tersimpan → %s/PLAN.md", s.Dir())
	if autoApprove {
		s.AppendTimeline("PLAN AUTO-APPROVED (Goal Mode)")
		e.info(LSuccess, "🎯 Goal Auto-Approve aktif — langsung mulai loop CODE → VERIFY → REVIEW")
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
			e.finishMaxIter(s.MaxIter, cfg.MaxIter)
			return nil
		}
		if !first {
			e.info(LDim, "⏱  jeda %s sebelum iterasi %d…", cfg.IterDelay(), iter)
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
		}

		// ---- Phase 4, gate 1: local verifier (0 quota)
		e.setPhase(PhaseVerify, fmt.Sprintf("Fase 4 · Gerbang 1 — verifikasi lokal · iterasi %d/%d", iter, s.MaxIter))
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
			e.update(func(s *Session) {
				s.Verdict = VerdictApprove
				s.CompletedIter = iter
				s.Status = StatusSuccess
				s.ResumeAt = ""
				s.PauseReason = ""
			})
			e.success(iter)
			return nil
		}
		e.update(func(s *Session) {
			s.Verdict = verdict
			s.LastFailure = "review"
			s.LastFeedback = "Reviewer independen: VERDICT " + verdict + "\n\n" + runner.TruncateMiddle(body, capFeedback)
			s.RecordAttempt(IterAttempt{
				Iter:    iter,
				Model:   cfg.HeavyModel,
				Outcome: "review_reject",
				Summary: SummarizeFailure(body, 120),
			})
			s.CompletedIter = iter
			s.ResumeAt = ""
		})
		e.info(LWarn, "↺ Reviewer: %s — temuan dikirim ke coder.", verdict)
	}
}

func (e *Engine) finishMaxIter(maxIter, nextExtra int) {
	e.update(func(s *Session) { s.Status = StatusMaxIter; s.PauseReason = "MAX_ITER tercapai" })
	e.displayPhase(PhaseIdle)
	e.info(LError, "✗ MAX_ITER (%d) tercapai tanpa APPROVE. Lihat /diff. /resume memberi %d iterasi tambahan.", maxIter, nextExtra)
	e.emit(MarkdownMsg{Body: "```\n" + GitDiffStat(e.Repo().Cwd) + "\n```"})
	e.awaitMode(AwaitIdle, "")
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
		s.LastFeedback = "Verifier lokal GAGAL:\n\n" + log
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
	e.info(LError, "✗ Gerbang 1 FAIL — reviewer dilewati, log error dikirim ke coder.")

	if sameCount >= 3 {
		e.pause(StatusPaused, fmt.Sprintf("watchdog: error verifier identik %dx (%s) — butuh arahan user", sameCount, errHash))
		e.info(LError, "🛑 WATCHDOG: Error verifier identik %dx berturut-turut (hash %s). Loop di-PAUSE — beri arahan atau /rewind lalu /resume.", sameCount, errHash)
		e.awaitMode(AwaitIdle, "")
		return true
	}
	if sameCount == 2 {
		e.update(func(s *Session) {
			s.FastFails = 2
			s.ForceReset = true
			s.CompactionNote = fmt.Sprintf("WATCHDOG: Error verifier identik 2x berturut-turut (hash %s). Pendekatan sebelumnya GAGAL — wajib ganti strategi!", errHash)
			s.AppendTimeline("WATCHDOG_ESCALATE iter=%d hash=%s", iter, errHash)
		})
		e.info(LWarn, "⚠ WATCHDOG: Error verifier identik 2x (hash %s) — compaction terstruktur + eskalasi ke model terkuat!", errHash)
	}
	return false
}

func (e *Engine) injectSteering(iter int, steers []string) {
	if len(steers) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("## ARAHAN STEERING DARI USER (WAJIB DIPATUHI)\n")
	for _, st := range steers {
		b.WriteString("- ")
		b.WriteString(strings.TrimSpace(st))
		b.WriteByte('\n')
	}
	block := strings.TrimSpace(b.String())
	e.info(LInfo, "📌 Menyuntikkan %d arahan steering ke iterasi %d…", len(steers), iter)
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
				s.CompactionNote = fmt.Sprintf("Auto-compact otomatis pada iterasi %d (konteks %d%% ≥ %d%%)", iter, snap.ContextPct, cfg.AutoCompactPct)
				_ = s.WriteDoc("COMPACT.md", BuildCompactionHandoff(s, cwd))
				s.AppendTimeline("AUTO_COMPACT iter=%d ctx=%d%%", iter, snap.ContextPct)
			})
			e.info(LWarn, "🗜️ Auto-compact dipicu (konteks %d%% ≥ %d%%) — reset conversation dengan handoff terstruktur.", snap.ContextPct, cfg.AutoCompactPct)
			s = e.session()
		}
	}
	model, reason, isFast := PickModel(s, cfg.HeavyModel, cfg.FastModel)
	fresh := NeedsFreshConversation(s, iter, cfg.ResetEvery)
	note := reason
	if fresh && iter > 1 {
		note += " · conversation di-reset (konteks ringkas)"
	}
	e.setPhase(PhaseCode, fmt.Sprintf("Fase 3 · CODE — coder · iterasi %d/%d · %s", iter, s.MaxIter, model))
	e.info(LDim, "model: %s (%s)", model, note)

	spec := runner.TruncateMiddle(s.ReadDoc("SPEC.md"), capSpec)
	plan := runner.TruncateMiddle(s.ReadDoc("PLAN.md"), capPlan)
	goalSec := goalSection(s)
	conventions := LoadRepoConventions(e.Repo())
	condensed := e.condensedCoderPrompt(s, iter, spec, plan, "")
	var prompt, conv string
	switch {
	case iter == 1 && (s.LastFailure == "" || s.LastFailure == "steer"):
		extra := ""
		if s.LastFeedback != "" {
			extra = "\n\n" + s.LastFeedback
		}
		prompt = prompts.Compose(prompts.Coder, e.repoContext(), conventions,
			e.pinnedFilesSection(),
			e.consumeBashContexts(),
			goalSec,
			"# SPEC.md\n"+spec, "# PLAN.md (APPROVED)\n"+plan,
			fmt.Sprintf("# INSTRUKSI\nIterasi %d/%d. Implementasikan PLAN secara penuh sekarang, termasuk unit test.%s", iter, s.MaxIter, extra))
	case fresh:
		prompt = e.condensedCoderPrompt(s, iter, spec, plan, e.consumeBashContexts())
	default:
		conv = s.ConvCoder
		bashSec := ""
		if bc := e.consumeBashContexts(); bc != "" {
			bashSec = bc + "\n\n"
		}
		prompt = fmt.Sprintf("%s# FEEDBACK — iterasi %d/%d\n\n%s\n\nPerbaiki semua masalah di atas secara presisi tanpa merusak perilaku lain. Jangan commit.",
			bashSec, iter, s.MaxIter, s.LastFeedback)
	}
	chain := cfg.EffectiveHeavyChain()
	if isFast {
		chain = cfg.EffectiveFastChain()
	}
	res, err := e.runAgent(ctx, agentRun{
		role:     prompts.Coder,
		model:    model,
		chain:    chain,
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
	if errors.Is(err, ErrRateLimited) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, ErrToolLoop) {
		var loops int
		e.update(func(s *Session) {
			s.ToolLoopCount++
			loops = s.ToolLoopCount
			s.LastFailure = "coder_error"
			s.LastFeedback = err.Error() + "\nHentikan pengulangan tool call dan ubah pendekatan!"
			s.CompactionNote = "WATCHDOG: " + err.Error() + " — pendekatan sebelumnya terjebak loop tool call."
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
			e.pause(StatusPaused, "watchdog: tool loop berulang 2x — butuh arahan user")
			e.info(LError, "🛑 WATCHDOG: Tool call berulang terdeteksi %dx. Loop di-PAUSE — beri arahan atau /rewind lalu /resume.", loops)
			e.awaitMode(AwaitIdle, "")
			return errWatchdogPause
		}
		e.info(LWarn, "⚠ WATCHDOG: %v — reset konteks terstruktur & eskalasi ke model terkuat.", err)
		return errIterationFailed
	}
	e.info(LError, "✗ coder error: %v", err)
	e.update(func(s *Session) {
		s.LastFailure = "coder_error"
		s.LastFeedback = "Run coder sebelumnya gagal/terputus: " + err.Error() + "\nPeriksa state working tree (git diff) dan lanjutkan implementasi."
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

func (e *Engine) condensedCoderPrompt(s *Session, iter int, spec, plan, bashCtx string) string {
	handoff := BuildCompactionHandoff(s, e.Repo().Cwd)
	return prompts.Compose(prompts.Coder, e.repoContext(), LoadRepoConventions(e.Repo()),
		bashCtx,
		goalSection(s),
		"# SPEC.md\n"+spec,
		"# PLAN.md (APPROVED)\n"+plan,
		fmt.Sprintf("# STATUS SAAT INI (COMPACTION HANDOFF — iterasi %d/%d)\n%s", iter, s.MaxIter, handoff),
		"# INSTRUKSI\nLanjutkan dari kondisi working tree saat ini tanpa mengulangi pendekatan yang gagal di atas, perbaiki feedback terakhir, dan pastikan seluruh PLAN terpenuhi. Jangan commit.")
}

func (e *Engine) reviewStep(ctx context.Context, iter int) (string, string, error) {
	s := e.session()
	cfg := e.Config()
	repo := e.Repo()
	e.setPhase(PhaseReview, fmt.Sprintf("Fase 4 · Gerbang 2 — reviewer independen · %s", cfg.HeavyModel))
	diff := GitDiff(repo.Cwd)
	diffNote := ""
	if len(diff) > capDiff {
		diffNote = "\n(diff dipotong — jalankan `git diff` sendiri untuk bagian lengkap)"
	}
	goalSec := goalSection(s)
	prompt := prompts.Compose(prompts.Reviewer, e.repoContext(), LoadRepoConventions(repo),
		goalSec,
		"# SPEC.md\n"+runner.TruncateMiddle(s.ReadDoc("SPEC.md"), capSpec),
		"# PLAN.md\n"+runner.TruncateMiddle(s.ReadDoc("PLAN.md"), capPlan),
		"# HASIL GERBANG 1 (verifier lokal): PASS",
		"# GIT DIFF (working tree vs HEAD)\n```diff\n"+runner.TruncateMiddle(diff, capDiff)+"\n```"+diffNote,
		sectionIf("# FILE BARU (untracked)\n", UntrackedContents(repo.Cwd, capUntracked)),
	)
	a := agentRun{role: prompts.Reviewer, model: cfg.HeavyModel, chain: cfg.EffectiveHeavyChain(), mode: cfg.ReadOnlyMode, prompt: prompt,
		timeout: 15 * time.Minute, log: fmt.Sprintf("iter-%02d-review.ndjson", iter)}
	var res runner.Result
	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		res, err = e.runAgent(ctx, a)
		if err == nil || errors.Is(err, ErrRateLimited) || ctx.Err() != nil {
			break
		}
		e.info(LWarn, "reviewer error (percobaan %d): %v", attempt, err)
	}
	if err != nil {
		return "", "", err
	}
	verdict, body := ParseVerdict(res.Response)
	_ = os.WriteFile(s.LogPath(fmt.Sprintf("iter-%02d-review.md", iter)), []byte(res.Response), 0o644)
	if verdict == VerdictUnknown {
		e.info(LWarn, "Reviewer tidak mengeluarkan baris VERDICT — dianggap REQUEST_CHANGES.")
		verdict = VerdictRequestChanges
		body = "Reviewer tidak mengikuti format VERDICT. Output reviewer:\n" + body
	}
	s.AppendTimeline("REVIEW iter=%d verdict=%s", iter, verdict)
	return verdict, body, nil
}

func (e *Engine) runVerifier(ctx context.Context, logName string) verifier.Report {
	var logF *os.File
	if s := e.session(); s != nil {
		if f, err := os.OpenFile(s.LogPath(logName), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644); err == nil {
			logF = f
		}
	}
	vp := e.activeVerifyPlan()
	if len(vp.Steps) == 0 {
		if vp.StackLabel() == "goal-skip" {
			e.info(LDim, "Verifikasi lokal dilewati oleh kontrak Goal — Gerbang 1 dianggap PASS.")
		} else {
			e.info(LWarn, "Tidak ada perintah verifikasi terdeteksi (set ORBIT_VERIFY untuk override) — Gerbang 1 dianggap PASS.")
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
			e.info(LWarn, "gagal menutup log verifikasi %s: %v", logName, cerr)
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
	e.mu.Lock()
	e.verify = status
	e.lastVerifyOut = rep.FailureLog(capFeedback)
	if e.lastVerifyOut == "" && status == "PASS" {
		e.lastVerifyOut = "Gerbang 1 PASS (semua perintah verifikasi lulus)"
	}
	if e.sess != nil {
		e.sess.VerifyStatus = status
		_ = e.sess.Save()
	}
	e.mu.Unlock()
	e.emitStatus()
	if status == "PASS" {
		e.info(LSuccess, "✓ Gerbang 1 PASS")
	}
	return rep
}

func (e *Engine) success(iter int) {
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
	summary := fmt.Sprintf(`## ✅ SELESAI — loop sukses

| | |
|---|---|
| Task | %s |
| Iterasi | %d/%d |
| Gerbang 1 (lokal) | PASS |
| Reviewer | VERDICT: APPROVE |
| Durasi sesi | %s |
| Token | %d |

### git diff --stat
`+"```"+`
%s
`+"```"+`

> Perubahan **belum di-commit**. Cek dengan `+"`/diff`"+`, lalu commit manual bila sudah puas.
> Ketik instruksi lanjutan atau task baru di bawah.`,
		oneLineStr(s.Task, 80), iter, s.MaxIter, dur, s.TotalTokens, stat)
	_ = s.WriteDoc("SUMMARY.md", summary)
	s.AppendTimeline("SUCCESS iter=%d", iter)
	e.emit(MarkdownMsg{Body: summary})
	e.awaitMode(AwaitIdle, "")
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

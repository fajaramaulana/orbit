package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"orbit/internal/prompts"
)

// StartTask begins Phase 1 (Discovery) for a new task.
func (e *Engine) StartTask(task string) error {
	task = strings.TrimSpace(task)
	if task == "" {
		return errors.New("task kosong")
	}
	return e.startJob("discovery", func(ctx context.Context) error {
		cfg := e.Config()
		s, err := NewSession(e.Repo(), task, cfg.MaxIter)
		if err != nil {
			return fmt.Errorf("gagal membuat sesi: %w", err)
		}
		s.Discovery = append(s.Discovery, Message{Role: "user", Text: e.ExpandContextMentions(task), At: time.Now()})
		if err := s.Save(); err != nil {
			return fmt.Errorf("gagal menyimpan sesi: %w", err)
		}
		s.AppendTimeline("START task=%q", task)
		e.mu.Lock()
		e.sess = s
		e.mu.Unlock()
		e.info(LDim, "Sesi %s · state: %s", s.ID, s.Dir())
		return e.interview(ctx)
	})
}

// Reply sends a discovery answer to the interviewer.
func (e *Engine) Reply(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	s := e.session()
	if s == nil || (s.Status != StatusDiscovery && s.Status != StatusInterrupted && s.Status != StatusPaused) {
		return errors.New("tidak ada sesi discovery aktif")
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

// FinishDiscovery (/done) writes SPEC.md and moves to Phase 2.
func (e *Engine) FinishDiscovery() error {
	if s := e.session(); s == nil || s.Phase != PhaseDiscovery {
		return errors.New("/done hanya berlaku saat fase DISCOVERY")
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
		return errors.New("feedback revisi kosong")
	}
	return e.startJob("plan", func(ctx context.Context) error { return e.planPhase(ctx, feedback) })
}

// Approve starts the autonomous loop (Phases 3–5).
func (e *Engine) Approve() error {
	s := e.session()
	if s == nil || s.ReadDoc("PLAN.md") == "" {
		return errors.New("belum ada PLAN untuk di-approve")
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
	e.info(LWarn, "Plan dibatalkan — kembali ke IDLE.")
	e.awaitMode(AwaitIdle, "")
}

// Quick runs a one-shot agy prompt outside the 5-phase cycle.
func (e *Engine) Quick(prompt string) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return errors.New("pemakaian: /quick <prompt>")
	}
	return e.startJob("quick", func(ctx context.Context) error {
		cfg := e.Config()
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: "⚡ QUICK · " + cfg.FastModel})
		promptBody := "# PERMINTAAN\n" + e.ExpandContextMentions(prompt)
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
		e.info(LSuccess, "✓ Quick selesai.")
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

// Verify (/verify) runs the local verifier manually.
func (e *Engine) Verify() error {
	return e.startJob("verify", func(ctx context.Context) error {
		prev := e.Snapshot().Phase
		e.setPhaseDisplayOnly(PhaseVerify, "Gerbang 1 · Verifikasi lokal (manual)")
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

// Sessions lists resumable sessions for this repo.
func (e *Engine) Sessions() []*Session { return ListSessions(e.Repo(), true) }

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
		return errors.New("tidak ada sesi aktif untuk /rewind")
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
		return fmt.Errorf("snapshot untuk iterasi %d tidak ditemukan", iter)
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
		s.PauseReason = fmt.Sprintf("rewind ke snapshot pra-iterasi %d (%s)", iter, short(target.Hash))
		s.AppendTimeline("REWIND iter=%d hash=%s", iter, short(target.Hash))
	})
	e.displayPhase(PhaseIdle)
	e.info(LSuccess, "↺ Working tree dikembalikan ke snapshot pra-iterasi %d (%s). Gunakan /diff untuk cek atau /resume untuk lanjut.", iter, short(target.Hash))
	e.awaitMode(AwaitIdle, "")
	return nil
}

// Compact (/compact [fokus]) builds a structured handoff summary, resets saved
// conversation IDs, and forces the next turn to start cleanly with the handoff.
func (e *Engine) Compact(focus ...string) error {
	if e.Busy() {
		return ErrBusy
	}
	s := e.session()
	if s == nil {
		return errors.New("tidak ada sesi aktif untuk /compact")
	}
	focusText := ""
	if len(focus) > 0 {
		focusText = strings.TrimSpace(strings.Join(focus, " "))
	}
	note := fmt.Sprintf("Manual compaction pada %s", time.Now().Format("15:04:05"))
	if focusText != "" {
		note += " · fokus: " + focusText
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
		return fmt.Errorf("gagal menulis COMPACT.md: %w", writeErr)
	}
	e.emit(MarkdownMsg{Body: "## 🗜️ Compaction Handoff\n\n" + handoff})
	e.info(LSuccess, "✓ Konteks di-compact & conversation di-reset. Iterasi berikutnya memakai handoff terstruktur.")
	return nil
}

// Resume continues a checkpointed session.
func (e *Engine) Resume(id string) error {
	if e.Busy() {
		return ErrBusy
	}
	s, err := LoadSession(e.Repo(), id)
	if err != nil {
		return fmt.Errorf("gagal memuat sesi %s: %w", id, err)
	}
	e.mu.Lock()
	e.sess = s
	if s.ExecMode != "" {
		e.execMode = s.ExecMode
	}
	e.pinnedFiles = append([]string(nil), s.PinnedFiles...)
	e.mu.Unlock()
	e.resetRateLimits()
	e.emit(ClearMsg{})
	e.info(LInfo, "↻ Melanjutkan sesi %s (%s, fase %s, iterasi %d/%d)", s.ID, s.Status, s.Phase, s.CompletedIter, s.MaxIter)
	e.emit(MarkdownMsg{Body: "**Task:** " + s.Task})
	if s.PauseReason != "" {
		e.info(LDim, "Alasan berhenti sebelumnya: %s", s.PauseReason)
	}
	goalDoc, spec, plan := s.ReadDoc("GOAL.md"), s.ReadDoc("SPEC.md"), s.ReadDoc("PLAN.md")
	e.emit(DocsMsg{Goal: goalDoc, Spec: spec, Plan: plan})
	s.AppendTimeline("RESUME from status=%s phase=%s", s.Status, s.Phase)

	switch s.Phase {
	case PhaseCode, PhaseVerify, PhaseReview:
		return e.startJob("loop", func(ctx context.Context) error {
			cfg := e.Config()
			e.update(func(s *Session) {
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
	default: // DISCOVERY / IDLE
		e.update(func(s *Session) { s.Status = StatusDiscovery; s.Phase = PhaseDiscovery; s.PauseReason = "" })
		e.setPhase(PhaseDiscovery, "")
		if t := s.Transcript(); t != "" {
			e.emit(MarkdownMsg{Body: t})
		}
		if n := len(s.Discovery); n == 0 || s.Discovery[n-1].Role == "user" {
			return e.startJob("discovery", e.interview)
		}
		e.awaitMode(AwaitDiscovery, "Lanjutkan menjawab, atau /done untuk menyusun PLAN.")
		return nil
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

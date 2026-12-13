package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

// ExecMode determines how user prompts submitted from the prompt box are run.
type ExecMode string

const (
	ModeLoop   ExecMode = "LOOP"   // full 5-phase autonomous loop
	ModeDirect ExecMode = "DIRECT" // direct coding turn with session context
	ModeAsk    ExecMode = "ASK"    // read-only exploration and Q&A
)

var execModeOrder = []ExecMode{ModeLoop, ModeDirect, ModeAsk}

// ParseExecMode normalizes a string into an ExecMode.
func ParseExecMode(s string) (ExecMode, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "LOOP":
		return ModeLoop, true
	case "DIRECT":
		return ModeDirect, true
	case "ASK":
		return ModeAsk, true
	}
	return "", false
}

// ExecMode returns the current execution mode.
func (e *Engine) ExecMode() ExecMode {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.execMode == "" {
		return ModeLoop
	}
	return e.execMode
}

// SetExecMode switches the active execution mode.
func (e *Engine) SetExecMode(m ExecMode) {
	if _, ok := ParseExecMode(string(m)); !ok {
		return
	}
	e.mu.Lock()
	e.execMode = m
	if e.sess != nil {
		e.sess.ExecMode = m
		_ = e.sess.Save()
	}
	e.mu.Unlock()
	e.emitStatus()
}

// CycleExecMode advances LOOP -> DIRECT -> ASK -> LOOP.
func (e *Engine) CycleExecMode() ExecMode {
	cur := e.ExecMode()
	next := ModeLoop
	for i, m := range execModeOrder {
		if m == cur {
			next = execModeOrder[(i+1)%len(execModeOrder)]
			break
		}
	}
	e.SetExecMode(next)
	return next
}

// RunDirectPrompt runs a prompt in DIRECT (auto edit) or ASK (read-only) mode,
// optionally overriding the model (used by custom commands).
func (e *Engine) RunDirectPrompt(mode ExecMode, prompt, modelOverride string) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return errors.New("empty prompt")
	}
	if mode != ModeDirect && mode != ModeAsk {
		return fmt.Errorf("mode %q is not DIRECT or ASK", mode)
	}
	jobName := strings.ToLower(string(mode))
	e.mu.Lock()
	e.lastDirectMode = mode
	e.lastDirectPrompt = prompt
	e.lastDirectModel = modelOverride
	e.mu.Unlock()
	return e.startJob(jobName, func(ctx context.Context) error {
		cfg := e.Config()
		role := prompts.Quick
		agyMode := cfg.CoderMode
		model := cfg.FastModel
		chain := cfg.EffectiveFastChain()
		title := "⚡ DIRECT · " + model
		modeInstr := "# MODE: DIRECT (Direct edit with session context)\nComplete the user's request directly in this repository. You may run `git commit`, `git push`, and other git operations when requested, but NEVER delete branches (`git branch -d`, `git branch -D`, `git push --delete`, `git push <remote> :<branch>`) or delete the repository (`gh repo delete`, removing `.git`/repo)."
		if mode == ModeAsk {
			agyMode = cfg.ReadOnlyMode
			if cfg.EconomyMode {
				model = cfg.FastModel
				chain = cfg.EffectiveFastChain()
			} else {
				model = cfg.HeavyModel
				chain = cfg.EffectiveHeavyChain()
			}
			title = "🔍 ASK (read-only) · " + model
			modeInstr = "# MODE: ASK (READ-ONLY)\nYou may only read/inspect the codebase and answer the user's question. NEVER create, modify, or delete any file, and NEVER run git write operations."
		}
		if modelOverride != "" {
			model = modelOverride
			chain = buildModelChain(modelOverride, chain)
		}
		e.displayPhase(PhaseIdle)
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: title})

		// Ensure ASK / DIRECT conversations are persisted in a resumable session
		// on disk so exiting and running `/resume` or `orbit sessions` restores them.
		s := e.session()
		if s == nil {
			ns, err := NewSession(e.Repo(), prompt, cfg.MaxIter)
			if err == nil {
				ns.ExecMode = mode
				ns.Phase = PhaseIdle
				ns.Status = StatusActive
				_ = ns.Save()
				e.mu.Lock()
				e.sess = ns
				e.mu.Unlock()
				s = ns
			}
		}

		var sections []string
		sections = append(sections, e.repoContext(), LoadRepoConventionsForTask(e.Repo(), prompt), FormatGuardrailsPrompt(cfg.EffectiveGuardrails(e.Repo())), e.memorySection(), e.pinnedFilesSection(), modeInstr)
		if s != nil {
			if spec := strings.TrimSpace(s.ReadDoc("SPEC.md")); spec != "" {
				sections = append(sections, "# SPEC.md\n"+runner.TruncateMiddle(spec, capSpec))
			}
			if plan := strings.TrimSpace(s.ReadDoc("PLAN.md")); plan != "" {
				sections = append(sections, "# PLAN.md\n"+runner.TruncateMiddle(plan, capPlan))
			}
			if hist := strings.TrimSpace(s.DirectTranscript()); hist != "" {
				sections = append(sections, "# CONVERSATION HISTORY SO FAR\n"+runner.TruncateMiddle(hist, capTranscript))
			}
		}
		bashCtx := e.consumeBashContexts()
		if bashCtx != "" {
			sections = append(sections, bashCtx)
		}
		expandedPrompt := e.ExpandContextMentions(prompt)
		sections = append(sections, "# USER REQUEST\n"+expandedPrompt)
		full := prompts.Compose(role, sections...)

		e.mu.Lock()
		conv := e.directConv
		if mode == ModeAsk {
			conv = e.askConv
		}
		e.mu.Unlock()
		if conv == "" && s != nil {
			if mode == ModeAsk {
				conv = s.ConvAsk
			} else {
				conv = s.ConvDirect
			}
		}

		eff := EffectiveEffort(cfg, role, mode == ModeDirect || cfg.EconomyMode, 0, false)
		run := agentRun{
			role:     role,
			model:    model,
			chain:    chain,
			effort:   eff,
			mode:     agyMode,
			prompt:   full,
			conv:     conv,
			fallback: full,
			note:     strings.ToLower(string(mode)),
		}
		if conv != "" {
			run.prompt = expandedPrompt
			if bashCtx != "" {
				run.prompt = bashCtx + "\n\n" + expandedPrompt
			}
		}

		var preSnapHash string
		if mode == ModeDirect {
			if repo := e.Repo(); repo.IsGit {
				if snap, err := CreateGitSnapshot(repo.Root, 0); err == nil {
					preSnapHash = snap
				}
			}
		}

		res, err := e.runAgent(ctx, run)
		if err != nil {
			return err
		}
		if mode == ModeDirect {
			if repo := e.Repo(); repo.IsGit {
				if _, violations := EnforcePostTurnGitGuard(repo.Root, preSnapHash, cfg.EffectiveGuardrails(repo)); len(violations) > 0 {
					e.RefreshRepo()
					e.info(LError, "🛡 Post-Turn Git Guard triggered — auto-reverted protected file(s): %s", strings.Join(violations, ", "))
				}
			}
			e.runLifecycleHook(ctx, HookPostCode, StatusSuccess)
		}
		usedModel := firstNonEmptyStr(res.Model, model)
		if res.ConversationID != "" {
			e.mu.Lock()
			if mode == ModeAsk {
				e.askConv = res.ConversationID
			} else {
				e.directConv = res.ConversationID
			}
			e.mu.Unlock()
		}
		e.update(func(s *Session) {
			if s.Phase == PhaseIdle && (s.ExecMode == ModeAsk || s.ExecMode == ModeDirect) {
				s.ExecMode = mode
				s.Status = StatusActive
			}
			if res.ConversationID != "" {
				if mode == ModeAsk {
					s.ConvAsk = res.ConversationID
				} else {
					s.ConvDirect = res.ConversationID
				}
			}
			s.LastModel = usedModel
			now := time.Now()
			s.DirectHistory = append(s.DirectHistory,
				Message{Role: "user", Text: prompt, At: now},
				Message{Role: "assistant", Text: strings.TrimSpace(res.Response), At: now},
			)
			if len(s.DirectHistory) > 40 {
				s.DirectHistory = s.DirectHistory[len(s.DirectHistory)-40:]
			}
			_ = s.WriteDoc("CHAT.md", s.DirectTranscript())
			s.AppendTimeline("%s turn model=%s", mode, usedModel)
		})
		var turnTele SessionTelemetry
		turnTele.RecordCall(NormalizeTelemetryRole(role), usedModel, res.Usage, res.Duration, cfg.Caveman)
		rep := EvaluateTokenEfficiency(turnTele, LoadGlobalStats(), e.efficiencyOptions(mode))
		lvl := LDim
		if rep.Verdict == EfficiencyBoros {
			lvl = LWarn
		}
		e.info(lvl, "%s", FormatTurnEfficiencyLine(rep, usedModel, eff))
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

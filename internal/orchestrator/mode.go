package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
		modeInstr := "# MODE: DIRECT (Direct edit with session context)\nComplete the user's request directly in this repository. Do not commit."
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
			modeInstr = "# MODE: ASK (READ-ONLY)\nYou may only read/inspect the codebase and answer the user's question. NEVER create, modify, or delete any file."
		}
		if modelOverride != "" {
			model = modelOverride
			chain = buildModelChain(modelOverride, chain)
		}
		e.displayPhase(PhaseIdle)
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: title})

		var sections []string
		sections = append(sections, e.repoContext(), LoadRepoConventionsForTask(e.Repo(), prompt), FormatGuardrailsPrompt(cfg.EffectiveGuardrails(e.Repo())), e.pinnedFilesSection(), modeInstr)
		if s := e.session(); s != nil {
			if spec := strings.TrimSpace(s.ReadDoc("SPEC.md")); spec != "" {
				sections = append(sections, "# SPEC.md\n"+runner.TruncateMiddle(spec, capSpec))
			}
			if plan := strings.TrimSpace(s.ReadDoc("PLAN.md")); plan != "" {
				sections = append(sections, "# PLAN.md\n"+runner.TruncateMiddle(plan, capPlan))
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

		res, err := e.runAgent(ctx, run)
		if err != nil {
			return err
		}
		if mode == ModeDirect {
			if repo := e.Repo(); repo.IsGit {
				if _, violations := EnforcePostTurnGitGuard(repo.Root, "", cfg.EffectiveGuardrails(repo)); len(violations) > 0 {
					e.RefreshRepo()
					e.info(LError, "🛡 Post-Turn Git Guard triggered — auto-reverted protected file(s): %s", strings.Join(violations, ", "))
				}
			}
			e.runLifecycleHook(ctx, HookPostCode, StatusSuccess)
		}
		if res.ConversationID != "" {
			e.mu.Lock()
			if mode == ModeAsk {
				e.askConv = res.ConversationID
			} else {
				e.directConv = res.ConversationID
			}
			e.mu.Unlock()
		}
		usedModel := firstNonEmptyStr(res.Model, model)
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

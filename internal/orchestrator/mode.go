package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"orbit/internal/prompts"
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
		return errors.New("prompt kosong")
	}
	if mode != ModeDirect && mode != ModeAsk {
		return fmt.Errorf("mode %q bukan DIRECT atau ASK", mode)
	}
	jobName := strings.ToLower(string(mode))
	return e.startJob(jobName, func(ctx context.Context) error {
		cfg := e.Config()
		role := prompts.Quick
		agyMode := cfg.CoderMode
		model := cfg.FastModel
		chain := cfg.EffectiveFastChain()
		title := "⚡ DIRECT · " + model
		modeInstr := "# MODE: DIRECT (Edit langsung dengan konteks sesi)\nKerjakan permintaan user langsung pada repository ini. Jangan commit."
		if mode == ModeAsk {
			agyMode = cfg.ReadOnlyMode
			model = cfg.HeavyModel
			chain = cfg.EffectiveHeavyChain()
			title = "🔍 ASK (read-only) · " + model
			modeInstr = "# MODE: ASK (READ-ONLY)\nKamu hanya boleh membaca/inspeksi codebase dan menjawab pertanyaan user. DILARANG membuat, mengubah, atau menghapus file apa pun."
		}
		if modelOverride != "" {
			model = modelOverride
			chain = buildModelChain(modelOverride, chain)
		}
		e.displayPhase(PhaseIdle)
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: title})

		var sections []string
		sections = append(sections, e.repoContext(), LoadRepoConventions(e.Repo()), e.pinnedFilesSection(), modeInstr)
		if s := e.session(); s != nil {
			if spec := strings.TrimSpace(s.ReadDoc("SPEC.md")); spec != "" {
				sections = append(sections, "# SPEC.md\n"+spec)
			}
			if plan := strings.TrimSpace(s.ReadDoc("PLAN.md")); plan != "" {
				sections = append(sections, "# PLAN.md\n"+plan)
			}
		}
		bashCtx := e.consumeBashContexts()
		if bashCtx != "" {
			sections = append(sections, bashCtx)
		}
		expandedPrompt := e.ExpandContextMentions(prompt)
		sections = append(sections, "# PERMINTAAN USER\n"+expandedPrompt)
		full := prompts.Compose(role, sections...)

		e.mu.Lock()
		conv := e.directConv
		if mode == ModeAsk {
			conv = e.askConv
		}
		e.mu.Unlock()

		run := agentRun{
			role:     role,
			model:    model,
			chain:    chain,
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
		if res.ConversationID != "" {
			e.mu.Lock()
			if mode == ModeAsk {
				e.askConv = res.ConversationID
			} else {
				e.directConv = res.ConversationID
			}
			e.mu.Unlock()
		}
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

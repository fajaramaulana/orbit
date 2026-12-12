package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
)

const maxRecentAgents = 6

func (e *Engine) registerAgent(act AgentActivity) string {
	e.mu.Lock()
	e.agentSeq++
	if act.ID == "" {
		act.ID = fmt.Sprintf("ag-%d", e.agentSeq)
	}
	if act.StartedAt.IsZero() {
		act.StartedAt = time.Now()
	}
	if act.Status == "" {
		act.Status = "running"
	}
	e.agents = append(e.agents, act)
	e.pruneAgentsLocked()
	e.mu.Unlock()
	e.emitStatus()
	return act.ID
}

func (e *Engine) updateAgentTool(id, toolName string) {
	if id == "" {
		return
	}
	e.mu.Lock()
	for i := range e.agents {
		if e.agents[i].ID == id {
			e.agents[i].CurrentTool = toolName
			break
		}
	}
	e.mu.Unlock()
	e.emitStatus()
}

func (e *Engine) finishAgent(id string, ok bool, tokens int, dur time.Duration) {
	if id == "" {
		return
	}
	e.mu.Lock()
	for i := range e.agents {
		if e.agents[i].ID == id {
			if ok {
				e.agents[i].Status = "done"
			} else {
				e.agents[i].Status = "failed"
			}
			e.agents[i].CurrentTool = ""
			e.agents[i].Tokens = tokens
			if dur > 0 {
				e.agents[i].Duration = dur
			} else {
				e.agents[i].Duration = time.Since(e.agents[i].StartedAt)
			}
			break
		}
	}
	e.pruneAgentsLocked()
	e.mu.Unlock()
	e.emitStatus()
}

func (e *Engine) pruneAgentsLocked() {
	var running, finished []AgentActivity
	for _, a := range e.agents {
		if a.Status == "running" {
			running = append(running, a)
		} else {
			finished = append(finished, a)
		}
	}
	if len(finished) > maxRecentAgents {
		finished = finished[len(finished)-maxRecentAgents:]
	}
	e.agents = append(finished, running...)
}

// AgentsSnapshot returns a copy of active and recent agent/subagent activities.
func (e *Engine) AgentsSnapshot() []AgentActivity {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.agents)
}

// RunSubagent runs a single dedicated subagent turn (research, review, or coder)
// with an optional model override, tracked live in the subagent panel.
func (e *Engine) RunSubagent(roleName, modelOverride, task string) error {
	task = strings.TrimSpace(task)
	if task == "" {
		return errors.New("usage: /subagent [research|review|coder] [--model <id>] <task>")
	}
	roleLow := strings.ToLower(strings.TrimSpace(roleName))
	if roleLow == "" {
		roleLow = "research"
	}
	return e.startJob("subagent:"+roleLow, func(ctx context.Context) error {
		cfg := e.Config()
		agyMode := cfg.ReadOnlyMode
		model := cfg.HeavyModel
		chain := cfg.EffectiveHeavyChain()
		rolePrompt := "# SUBAGENT ROLE: RESEARCH (READ-ONLY)\nInspect the codebase precisely to answer this task. NEVER modify files."

		switch roleLow {
		case "coder", "edit":
			agyMode = cfg.CoderMode
			model = cfg.FastModel
			chain = cfg.EffectiveFastChain()
			rolePrompt = "# SUBAGENT ROLE: CODER\nImplement the requested code changes precisely without committing."
		case "review", "reviewer", "security":
			agyMode = cfg.ReadOnlyMode
			model = cfg.HeavyModel
			chain = cfg.EffectiveHeavyChain()
			rolePrompt = "# SUBAGENT ROLE: " + strings.ToUpper(roleLow) + " (READ-ONLY)\nAudit the code and identify bugs, security risks, or regressions. NEVER modify files."
		}
		if strings.TrimSpace(modelOverride) != "" {
			model = strings.TrimSpace(modelOverride)
			chain = buildModelChain(model, chain)
		}

		e.emit(PhaseMsg{Phase: PhaseIdle, Title: fmt.Sprintf("🤖 SUBAGENT (%s) · %s", roleLow, model)})
		isWriteRole := roleLow == "coder" || roleLow == "edit"
		repo := e.Repo()
		guardrails := cfg.EffectiveGuardrails(repo)
		var guardSec string
		var preSnapHash string
		if isWriteRole {
			guardSec = FormatGuardrailsPrompt(guardrails)
			if repo.IsGit {
				if snap, err := CreateGitSnapshot(repo.Root, 0); err == nil {
					preSnapHash = snap
				}
			}
		}
		expanded := e.ExpandContextMentions(task)
		full := prompts.Compose(prompts.Quick, e.repoContext(), LoadRepoConventions(repo),
			guardSec, e.pinnedFilesSection(), e.consumeBashContexts(), rolePrompt, "# SUBAGENT TASK\n"+expanded)

		res, err := e.runAgent(ctx, agentRun{
			role:       prompts.Quick,
			agentName:  "subagent:" + roleLow,
			isSubagent: true,
			taskLabel:  oneLineStr(task, 50),
			model:      model,
			chain:      chain,
			effort:     EffectiveEffort(cfg, prompts.Quick, model == cfg.FastModel || cfg.EconomyMode, 0, false),
			mode:       agyMode,
			prompt:     full,
			note:       "subagent:" + roleLow,
		})
		if err != nil {
			return err
		}
		if isWriteRole && repo.IsGit {
			if _, violations := EnforcePostTurnGitGuard(repo.Root, preSnapHash, guardrails); len(violations) > 0 {
				e.RefreshRepo()
				e.info(LError, "🛡 Post-Turn Git Guard triggered — auto-reverted protected file(s): %s", strings.Join(violations, ", "))
			}
		}
		if res.Response != "" {
			e.info(LSuccess, "✓ Subagent %s (%s) finished.", roleLow, firstNonEmptyStr(res.Model, model))
		}
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

// RunParallelSubagents fans out multiple independent read-only subagents in
// parallel goroutines, showing live status & model for every worker simultaneously.
func (e *Engine) RunParallelSubagents(tasks []string) error {
	var clean []string
	for _, t := range tasks {
		if s := strings.TrimSpace(t); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) < 2 {
		return errors.New("usage: /parallel <task 1> ;; <task 2> [;; <task 3>...]")
	}
	if len(clean) > 6 {
		clean = clean[:6]
	}

	return e.startJob(fmt.Sprintf("parallel(%d)", len(clean)), func(ctx context.Context) error {
		cfg := e.Config()
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: fmt.Sprintf("⚡ PARALLEL SUBAGENTS (%d workers · %s)", len(clean), cfg.FastModel)})

		type workerResult struct {
			idx   int
			task  string
			model string
			out   string
			err   error
			dur   time.Duration
		}
		results := make([]workerResult, len(clean))
		var wg sync.WaitGroup
		pctx, pcancel := context.WithCancel(ctx)
		defer pcancel()
		var failMu sync.Mutex
		var firstFailErr error
		setFailErr := func(err error) {
			failMu.Lock()
			if firstFailErr == nil {
				firstFailErr = err
			}
			failMu.Unlock()
			pcancel()
		}
		repoCtx := e.repoContext()
		convCtx := LoadRepoConventions(e.Repo())
		pinCtx := e.pinnedFilesSection()

		for i, task := range clean {
			wg.Add(1)
			go func(idx int, tsk string) {
				defer wg.Done()
				start := time.Now()
				name := fmt.Sprintf("parallel-%d", idx+1)
				model := cfg.FastModel
				if idx == 0 {
					model = cfg.HeavyModel
				}
				chain := cfg.EffectiveFastChain()
				if idx == 0 {
					chain = cfg.EffectiveHeavyChain()
				}
				full := prompts.Compose(prompts.Quick, repoCtx, convCtx, pinCtx,
					"# SUBAGENT ROLE: PARALLEL RESEARCH (READ-ONLY)\nFocus strictly on the sub-task below. NEVER modify files. Provide a sharp, actionable summary.",
					"# SUB-TASK\n"+e.ExpandContextMentions(tsk))
				res, err := e.runAgent(pctx, agentRun{
					role:       prompts.Quick,
					agentName:  name,
					isSubagent: true,
					taskLabel:  oneLineStr(tsk, 48),
					model:      model,
					chain:      chain,
					effort:     EffectiveEffort(cfg, prompts.Quick, idx > 0 || cfg.EconomyMode, 0, false),
					mode:       cfg.ReadOnlyMode,
					prompt:     full,
					note:       name,
					quiet:      true,
				})
				if err != nil && (IsFailFastError(err) || errors.Is(err, ErrRateLimited)) {
					setFailErr(err)
				}
				results[idx] = workerResult{
					idx:   idx,
					task:  tsk,
					model: firstNonEmptyStr(res.Model, model),
					out:   strings.TrimSpace(res.Response),
					err:   err,
					dur:   time.Since(start),
				}
			}(i, task)
		}
		wg.Wait()
		if firstFailErr != nil {
			return firstFailErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var report strings.Builder
		fmt.Fprintf(&report, "## ⚡ Parallel Subagents Result (%d workers)\n\n", len(results))
		okCount := 0
		for _, r := range results {
			status := "✓"
			if r.err != nil {
				status = "✗"
			} else {
				okCount++
			}
			fmt.Fprintf(&report, "### %s Worker %d (`%s` · %s) — %s\n\n",
				status, r.idx+1, r.model, r.dur.Round(100*time.Millisecond), oneLineStr(r.task, 80))
			if r.err != nil {
				fmt.Fprintf(&report, "> Error: %v\n\n", r.err)
			} else {
				fmt.Fprintf(&report, "%s\n\n", r.out)
			}
		}
		e.emit(MarkdownMsg{Body: report.String()})
		e.info(LSuccess, "✓ Parallel complete: %d/%d subagents succeeded.", okCount, len(results))
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

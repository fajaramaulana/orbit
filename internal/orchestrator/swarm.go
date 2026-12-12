package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
)

const maxSwarmWorkers = 4

// RunSwarm fans out independent Coder workers in isolated git worktrees so
// multiple modules/tasks can be implemented concurrently without file conflicts.
// All workers use the official runner/model-chain path and ToS guardrails.
func (e *Engine) RunSwarm(tasks []string) error {
	var clean []string
	for _, t := range tasks {
		if s := strings.TrimSpace(t); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) < 2 {
		return errors.New("usage: /swarm <task 1> ;; <task 2> [;; <task 3>...]")
	}
	if len(clean) > maxSwarmWorkers {
		clean = clean[:maxSwarmWorkers]
	}
	repo := e.Repo()
	if !repo.IsGit {
		return ErrNotGitRepo
	}

	return e.startJob(fmt.Sprintf("swarm(%d)", len(clean)), func(ctx context.Context) error {
		cfg := e.Config()
		stamp := "swarm-" + newID()
		e.emit(PhaseMsg{Phase: PhaseIdle, Title: fmt.Sprintf("🐝 SWARM (%d isolated worktree workers · %s)", len(clean), cfg.HeavyModel)})

		type workerSpec struct {
			idx    int
			task   string
			branch string
			dir    string
		}
		specs := make([]workerSpec, 0, len(clean))
		cleanupWorktree := func(sp workerSpec, deleteBranch bool) {
			_ = RemoveWorktree(repo, sp.dir)
			if deleteBranch {
				cmd := exec.Command("git", "branch", "-D", sp.branch)
				cmd.Dir = repo.Root
				cmd.Stdin = nil
				_ = cmd.Run()
			}
		}

		for i, tsk := range clean {
			branch := fmt.Sprintf("orbit-%s-w%d", stamp, i+1)
			wtDir := filepath.Join(filepath.Dir(repo.Root), fmt.Sprintf("%s-%s", filepath.Base(repo.Root), branch))
			createdDir, err := AddWorktree(repo, branch, wtDir)
			if err != nil {
				for _, prev := range specs {
					cleanupWorktree(prev, true)
				}
				return err
			}
			specs = append(specs, workerSpec{
				idx:    i,
				task:   tsk,
				branch: branch,
				dir:    createdDir,
			})
		}

		type swarmResult struct {
			spec     workerSpec
			model    string
			out      string
			diffStat string
			dirty    bool
			err      error
			dur      time.Duration
		}
		results := make([]swarmResult, len(specs))
		var wg sync.WaitGroup
		sctx, scancel := context.WithCancel(ctx)
		defer scancel()
		var failMu sync.Mutex
		var firstFailErr error
		setFailErr := func(err error) {
			failMu.Lock()
			if firstFailErr == nil {
				firstFailErr = err
			}
			failMu.Unlock()
			scancel()
		}

		convCtx := LoadRepoConventions(repo)
		pinCtx := e.pinnedFilesSection()
		guardrails := cfg.EffectiveGuardrails(repo)
		guardSec := FormatGuardrailsPrompt(guardrails)

		for i, sp := range specs {
			wg.Add(1)
			go func(idx int, w workerSpec) {
				defer wg.Done()
				start := time.Now()
				name := fmt.Sprintf("swarm-%d", idx+1)
				wRepo := repo
				wRepo.Cwd = w.dir
				wRepo.Root = w.dir
				wRepo.Branch = w.branch
				wRepo.IsWorktree = true
				wRepo.WorktreeName = filepath.Base(w.dir)
				wRepo.MainRepo = repo.Root
				wRepoCtx := e.repoContextForDir(wRepo)
				full := prompts.Compose(prompts.Coder, wRepoCtx, convCtx, guardSec, pinCtx,
					fmt.Sprintf("# SWARM WORKER %d (ISOLATED WORKTREE)\nYou are working in an isolated git worktree (%s on branch %s). Focus strictly on your assigned sub-task. Keep changes clean and minimal.", idx+1, w.dir, w.branch),
					"# SUB-TASK\n"+e.ExpandContextMentions(w.task))
				res, err := e.runAgent(sctx, agentRun{
					role:       prompts.Coder,
					agentName:  name,
					isSubagent: true,
					taskLabel:  oneLineStr(w.task, 48),
					model:      cfg.HeavyModel,
					chain:      cfg.EffectiveHeavyChain(),
					effort:     EffectiveEffort(cfg, prompts.Coder, cfg.EconomyMode, 0, false),
					mode:       cfg.CoderMode,
					dir:        w.dir,
					prompt:     full,
					note:       name,
					quiet:      true,
				})
				if err != nil && (IsFailFastError(err) || errors.Is(err, ErrRateLimited)) {
					setFailErr(err)
				}
				if _, violations := EnforcePostTurnGitGuard(w.dir, "", guardrails); len(violations) > 0 {
					e.info(LError, "🛡 %s Post-Turn Git Guard triggered — auto-reverted protected file(s): %s", name, strings.Join(violations, ", "))
				}
				statusOut, _ := gitOut(w.dir, "status", "--porcelain")
				diffStat, _ := gitOut(w.dir, "diff", "--stat")
				dirty := strings.TrimSpace(statusOut) != ""
				results[idx] = swarmResult{
					spec:     w,
					model:    firstNonEmptyStr(res.Model, cfg.HeavyModel),
					out:      strings.TrimSpace(res.Response),
					diffStat: strings.TrimSpace(diffStat),
					dirty:    dirty,
					err:      err,
					dur:      time.Since(start),
				}
			}(i, sp)
		}
		wg.Wait()

		for _, r := range results {
			if !r.dirty {
				cleanupWorktree(r.spec, true)
			}
		}

		if firstFailErr != nil {
			return firstFailErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var report strings.Builder
		fmt.Fprintf(&report, "## 🐝 Swarm Result (%d workers)\n\n", len(results))
		okCount := 0
		for _, r := range results {
			icon := "✓"
			if r.err != nil {
				icon = "✗"
			} else {
				okCount++
			}
			fmt.Fprintf(&report, "### %s Worker %d (`%s` · %s) — %s\n",
				icon, r.spec.idx+1, r.model, r.dur.Round(100*time.Millisecond), oneLineStr(r.spec.task, 80))
			if r.dirty {
				fmt.Fprintf(&report, "- Branch: `%s` | Worktree: `%s`\n", r.spec.branch, r.spec.dir)
				if r.diffStat != "" {
					fmt.Fprintf(&report, "- Changes:\n```\n%s\n```\n", r.diffStat)
				}
			} else {
				report.WriteString("- No file changes (worktree cleaned up)\n")
			}
			if r.err != nil {
				fmt.Fprintf(&report, "\n> Error: %v\n\n", r.err)
			} else if r.out != "" {
				fmt.Fprintf(&report, "\n%s\n\n", r.out)
			}
		}
		e.emit(MarkdownMsg{Body: report.String()})
		e.info(LSuccess, "✓ Swarm complete: %d/%d workers succeeded.", okCount, len(results))
		e.awaitMode(e.currentAwait(), "")
		return nil
	})
}

package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Lifecycle hook event names matching config.toml [hooks] keys.
const (
	HookPreVerify = "pre_verify"
	HookPostCode  = "post_code"
	HookOnDone    = "on_done"
	HookOnFail    = "on_fail"
)

// HookTimeout bounds a single lifecycle hook invocation.
var HookTimeout = 2 * time.Minute

// HookEnv carries runtime metadata exported as ORBIT_* environment variables
// to lifecycle hook commands.
type HookEnv struct {
	SessionID string
	Repo      string
	Status    string
	Iteration int
	Goal      string
}

// EnvSlice returns the ORBIT_* environment variables for HookEnv.
func (h HookEnv) EnvSlice() []string {
	return []string{
		"ORBIT_SESSION_ID=" + h.SessionID,
		"ORBIT_REPO=" + h.Repo,
		"ORBIT_STATUS=" + h.Status,
		"ORBIT_ITERATION=" + strconv.Itoa(h.Iteration),
		"ORBIT_GOAL=" + h.Goal,
	}
}

// HookResult captures the outcome of running one lifecycle hook.
type HookResult struct {
	Event    string
	Cmd      string
	ExitCode int
	Output   string
	Duration time.Duration
	Err      error
}

// OK reports whether the hook exited cleanly with status 0.
func (r HookResult) OK() bool { return r.ExitCode == 0 && r.Err == nil }

// CommandFor returns the configured shell command for the given hook event.
func (h HooksConfig) CommandFor(event string) string {
	switch event {
	case HookPreVerify:
		return strings.TrimSpace(h.PreVerify)
	case HookPostCode:
		return strings.TrimSpace(h.PostCode)
	case HookOnDone:
		return strings.TrimSpace(h.OnDone)
	case HookOnFail:
		return strings.TrimSpace(h.OnFail)
	default:
		return ""
	}
}

// RunHook executes a lifecycle hook shell command in dir with ORBIT_* env vars.
func RunHook(parent context.Context, dir, event, cmdStr string, env HookEnv) HookResult {
	res := HookResult{Event: event, Cmd: cmdStr}
	cmdStr = strings.TrimSpace(cmdStr)
	if cmdStr == "" {
		return res
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, HookTimeout)
	defer cancel()

	start := time.Now()
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), env.EnvSlice()...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Start(); err != nil {
		res.ExitCode = 127
		res.Err = err
		res.Output = err.Error()
		res.Duration = time.Since(start)
		return res
	}
	pgid := cmd.Process.Pid

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var werr error
	select {
	case werr = <-waitCh:
	case <-ctx.Done():
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		select {
		case werr = <-waitCh:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			werr = <-waitCh
		}
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)

	res.Duration = time.Since(start)
	res.Output = strings.TrimSpace(buf.String())
	if werr != nil {
		var ee *exec.ExitError
		if errors.As(werr, &ee) {
			res.ExitCode = ee.ExitCode()
			if res.ExitCode == -1 {
				res.ExitCode = 130
			}
		} else {
			res.ExitCode = -1
			res.Err = werr
		}
	}
	if ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		if res.ExitCode == 0 {
			res.ExitCode = 124
		}
		if res.Output != "" {
			res.Output += "\n"
		}
		res.Output += fmt.Sprintf("[orbit] hook %s timed out after %s", event, HookTimeout)
	}
	return res
}

func (e *Engine) buildHookEnv(statusOverride string) HookEnv {
	snap := e.Snapshot()
	repo := e.Repo()
	st := snap.Status
	if statusOverride != "" {
		st = statusOverride
	}
	goal := snap.Task
	if s := e.session(); s != nil && s.Goal != nil && strings.TrimSpace(s.Goal.Objective) != "" {
		goal = strings.TrimSpace(s.Goal.Objective)
	}
	return HookEnv{
		SessionID: snap.SessionID,
		Repo:      repo.Cwd,
		Status:    st,
		Iteration: snap.Iter,
		Goal:      goal,
	}
}

// runLifecycleHook runs the configured hook for event if set. Returns nil when
// no hook is configured for that event.
func (e *Engine) runLifecycleHook(ctx context.Context, event, statusOverride string) *HookResult {
	repo := e.Repo()
	hooks := e.Config().EffectiveHooks(repo)
	cmdStr := hooks.CommandFor(event)
	if cmdStr == "" {
		return nil
	}
	env := e.buildHookEnv(statusOverride)
	res := RunHook(ctx, repo.Cwd, event, cmdStr, env)
	if s := e.session(); s != nil {
		s.AppendTimeline("HOOK event=%s exit=%d dur=%s", event, res.ExitCode, res.Duration.Round(time.Millisecond))
	}
	if res.OK() {
		e.info(LDim, "🪝 hook %s: OK (%s)", event, res.Duration.Round(time.Millisecond))
	} else {
		e.info(LWarn, "🪝 hook %s: FAIL (exit %d)", event, res.ExitCode)
	}
	return &res
}

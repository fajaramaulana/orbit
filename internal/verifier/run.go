package verifier

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// StepResult is the outcome of one verification step.
type StepResult struct {
	Step     Step
	ExitCode int
	Output   string // full combined output
	Duration time.Duration
	Err      error
}

// OK reports whether the step passed.
func (r StepResult) OK() bool { return r.ExitCode == 0 && r.Err == nil }

// Report aggregates a full verification run.
type Report struct {
	Results  []StepResult
	Skipped  bool // no steps detected
	Canceled bool
}

// Passed is true only when every step passed (an empty plan counts as pass).
func (r Report) Passed() bool {
	if r.Canceled {
		return false
	}
	for _, s := range r.Results {
		if !s.OK() {
			return false
		}
	}
	return true
}

// FailureLog returns a compact log of failing steps (tail of each output),
// suitable to feed back to the coder.
func (r Report) FailureLog(maxBytes int) string {
	var b strings.Builder
	for _, s := range r.Results {
		if s.OK() {
			continue
		}
		fmt.Fprintf(&b, "### %s (exit %d)\n$ %s\n```\n%s\n```\n\n", s.Step.Name, s.ExitCode, s.Step.Cmd, tailLines(s.Output, 150))
	}
	out := b.String()
	if maxBytes > 0 && len(out) > maxBytes {
		out = "…\n" + out[len(out)-maxBytes:]
	}
	return strings.TrimSpace(out)
}

// FailedKinds returns the set of step kinds that failed.
func (r Report) FailedKinds() map[string]bool {
	m := map[string]bool{}
	for _, s := range r.Results {
		if !s.OK() {
			m[s.Step.Kind] = true
		}
	}
	return m
}

// Hooks receive live progress.
type Hooks struct {
	OnStepStart func(Step)
	OnLine      func(Step, string)
	OnStepEnd   func(StepResult)
}

// StepTimeout bounds each step.
var StepTimeout = 15 * time.Minute

// Run executes every step of plan in dir (all steps run so the coder gets the
// full picture). Each step runs in its own process group so Ctrl+C / ctx
// cancellation never leaves orphans.
func Run(ctx context.Context, dir string, plan Plan, h Hooks, log io.Writer) Report {
	var rep Report
	if len(plan.Steps) == 0 {
		rep.Skipped = true
		return rep
	}
	lw := &safeLogWriter{w: log}
	for _, st := range plan.Steps {
		if ctx.Err() != nil {
			rep.Canceled = true
			break
		}
		if h.OnStepStart != nil {
			h.OnStepStart(st)
		}
		lw.printf("\n$ %s\n", st.Cmd)
		res := runStep(ctx, dir, st, h, lw)
		rep.Results = append(rep.Results, res)
		lw.printf("[exit %d in %s]\n", res.ExitCode, res.Duration.Round(time.Millisecond))
		if h.OnStepEnd != nil {
			h.OnStepEnd(res)
		}
		if ctx.Err() != nil {
			rep.Canceled = true
			break
		}
	}
	return rep
}

type safeLogWriter struct {
	mu     sync.Mutex
	w      io.Writer
	failed bool
}

func (l *safeLogWriter) printf(format string, a ...any) {
	if l == nil || l.w == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed {
		return
	}
	if _, err := fmt.Fprintf(l.w, format, a...); err != nil {
		l.failed = true
	}
}

func (l *safeLogWriter) println(s string) {
	l.printf("%s\n", s)
}

func runStep(parent context.Context, dir string, st Step, h Hooks, lw *safeLogWriter) StepResult {
	ctx, cancel := context.WithTimeout(parent, StepTimeout)
	defer cancel()
	start := time.Now()
	cmd := exec.Command("sh", "-c", st.Cmd)
	if strings.TrimSpace(st.Dir) != "" {
		cmd.Dir = st.Dir
	} else {
		cmd.Dir = dir
	}
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "CI=true", "NO_COLOR=1", "TERM=dumb")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw, err := os.Pipe()
	if err != nil {
		return StepResult{Step: st, ExitCode: -1, Err: err}
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		return StepResult{Step: st, ExitCode: 127, Err: errors.Join(err, closePipe(&pr), closePipe(&pw)), Output: err.Error()}
	}
	if err := closePipe(&pw); err != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		_ = closePipe(&pr)
		return StepResult{Step: st, ExitCode: -1, Err: err}
	}
	pgid := cmd.Process.Pid

	var out strings.Builder
	var mu sync.Mutex
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		br := bufio.NewReaderSize(pr, 64*1024)
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				line = strings.TrimRight(line, "\r\n")
				mu.Lock()
				if out.Len() < 4<<20 {
					out.WriteString(line)
					out.WriteByte('\n')
				}
				mu.Unlock()
				lw.println(line)
				if h.OnLine != nil {
					h.OnLine(st, line)
				}
			}
			if err != nil {
				return
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var werr error
	select {
	case werr = <-waitCh:
	case <-ctx.Done():
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		select {
		case werr = <-waitCh:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			werr = <-waitCh
		}
	}
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = closePipe(&pr)
		<-readDone
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	closeErr := closePipe(&pr)

	res := StepResult{Step: st, Duration: time.Since(start)}
	mu.Lock()
	res.Output = out.String()
	mu.Unlock()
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
	if closeErr != nil && res.Err == nil {
		res.Err = closeErr
	}
	if ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		res.Output += fmt.Sprintf("\n[orbit] step timeout setelah %s\n", StepTimeout)
		if res.ExitCode == 0 {
			res.ExitCode = 124
		}
	}
	return res
}

func closePipe(f **os.File) error {
	if f == nil || *f == nil {
		return nil
	}
	err := (*f).Close()
	*f = nil
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

func tailLines(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return fmt.Sprintf("… (%d lines hidden)\n", len(lines)-n) + strings.Join(lines[len(lines)-n:], "\n")
}

package verifier

import (
	"bufio"
	"bytes"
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
	"unicode/utf8"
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
	var failed []StepResult
	for _, s := range r.Results {
		if !s.OK() {
			failed = append(failed, s)
		}
	}
	if len(failed) == 0 {
		return ""
	}
	var b strings.Builder
	perStep := 0
	if maxBytes > 0 {
		perStep = maxBytes / len(failed)
	}
	for _, s := range failed {
		header := fmt.Sprintf("### %s (exit %d)\n$ %s\n```\n", s.Step.Name, s.ExitCode, s.Step.Cmd)
		footer := "\n```\n\n"
		body := tailLines(s.Output, 150)
		if perStep > 0 {
			avail := perStep - len(header) - len(footer)
			if avail < 64 {
				avail = 64
			}
			if len(body) > avail {
				body = tailUTF8(body, avail)
			}
		}
		b.WriteString(header)
		b.WriteString(body)
		b.WriteString(footer)
	}
	out := strings.TrimSpace(b.String())
	if maxBytes > 0 && len(out) > maxBytes {
		out = strings.TrimSpace(tailUTF8(out, maxBytes))
	}
	return out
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

	out := newCappedTailBuffer(maxStepOutputBytes)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		readVerifierLines(pr, func(line string) {
			out.WriteLine(line)
			lw.println(line)
			if h.OnLine != nil {
				h.OnLine(st, line)
			}
		})
	}()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var werr error
	select {
	case werr = <-waitCh:
	case <-ctx.Done():
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		killTimer := time.NewTimer(3 * time.Second)
		select {
		case werr = <-waitCh:
			killTimer.Stop()
		case <-killTimer.C:
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			werr = <-waitCh
		}
	}
	drainTimer := time.NewTimer(2 * time.Second)
	select {
	case <-readDone:
		drainTimer.Stop()
	case <-drainTimer.C:
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = closePipe(&pr)
		<-readDone
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	closeErr := closePipe(&pr)

	res := StepResult{Step: st, Duration: time.Since(start), Output: out.String()}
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
		res.Output += fmt.Sprintf("\n[orbit] step timed out after %s\n", StepTimeout)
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

func tailUTF8(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	prefix := "…\n"
	if max <= len(prefix) {
		start := len(s) - max
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		return s[start:]
	}
	keep := max - len(prefix)
	start := len(s) - keep
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return prefix + s[start:]
}

const (
	maxStepOutputBytes   = 4 << 20
	maxVerifierLineBytes = 256 * 1024
)

type cappedTailBuffer struct {
	mu        sync.Mutex
	max       int
	buf       []byte
	truncated bool
}

func newCappedTailBuffer(max int) *cappedTailBuffer {
	return &cappedTailBuffer{max: max}
}

func (b *cappedTailBuffer) WriteLine(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, line...)
	b.buf = append(b.buf, '\n')
	if b.max > 0 && len(b.buf) > b.max+b.max/4 {
		drop := len(b.buf) - b.max
		if idx := bytes.IndexByte(b.buf[drop:], '\n'); idx >= 0 && drop+idx+1 < len(b.buf) {
			drop += idx + 1
		} else {
			for drop < len(b.buf) && !utf8.RuneStart(b.buf[drop]) {
				drop++
			}
		}
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
		b.truncated = true
	}
}

func (b *cappedTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf
	if b.max > 0 && len(s) > b.max {
		drop := len(s) - b.max
		if idx := bytes.IndexByte(s[drop:], '\n'); idx >= 0 && drop+idx+1 < len(s) {
			drop += idx + 1
		} else {
			for drop < len(s) && !utf8.RuneStart(s[drop]) {
				drop++
			}
		}
		s = s[drop:]
		b.truncated = true
	}
	if b.truncated {
		return "… (earlier output truncated)\n" + string(s)
	}
	return string(s)
}

func readVerifierLines(r io.Reader, fn func(string)) {
	br := bufio.NewReaderSize(r, 64*1024)
	var spill bytes.Buffer
	overflowed := false
	for {
		frag, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			if !overflowed {
				if spill.Len()+len(frag) > maxVerifierLineBytes {
					if rem := maxVerifierLineBytes - spill.Len(); rem > 0 {
						spill.Write(frag[:rem])
					}
					overflowed = true
				} else {
					spill.Write(frag)
				}
			}
			continue
		}
		var raw []byte
		if spill.Len() > 0 || overflowed {
			if !overflowed {
				if spill.Len()+len(frag) > maxVerifierLineBytes {
					if rem := maxVerifierLineBytes - spill.Len(); rem > 0 {
						spill.Write(frag[:rem])
					}
				} else {
					spill.Write(frag)
				}
			}
			raw = spill.Bytes()
		} else {
			raw = frag
		}
		if len(raw) > 0 {
			line := strings.TrimRight(string(raw), "\r\n")
			fn(line)
		}
		spill.Reset()
		overflowed = false
		if err != nil {
			return
		}
	}
}

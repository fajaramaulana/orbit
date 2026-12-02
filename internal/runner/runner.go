package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Options configures one non-interactive `agy` invocation.
type Options struct {
	Binary          string        // path to agy (FindBinary() when empty)
	Dir             string        // working directory (the target repo)
	Prompt          string        // full prompt text (role prompt + context)
	Model           string        // --model
	Effort          string        // --effort (low|medium|high|xhigh|max)
	Mode            string        // --mode (accept-edits|auto|plan); empty = agy default
	Conversation    string        // --conversation <id>; empty = new conversation
	PrintTimeout    time.Duration // --print-timeout
	SkipPermissions bool          // --dangerously-skip-permissions (opt-in only)
	ExtraArgs       []string
	Env             []string
	RawLog          io.Writer // optional sink for raw stdout/stderr lines
	KillGrace       time.Duration
}

// Result summarises a finished invocation.
type Result struct {
	ConversationID string
	Model          string
	Status         string
	Response       string
	ErrorText      string
	Usage          *Usage
	ExitCode       int
	GotResult      bool
	Stderr         []string // tail of stderr lines
	Duration       time.Duration
	Canceled       bool
}

// OK reports whether the turn completed successfully.
func (r Result) OK() bool {
	if r.Canceled {
		return false
	}
	if r.GotResult {
		return strings.EqualFold(r.Status, "SUCCESS") || strings.EqualFold(r.Status, "OK") ||
			(r.Status == "" && r.ExitCode == 0 && r.ErrorText == "")
	}
	return r.ExitCode == 0 && strings.TrimSpace(r.Response) != ""
}

// Diagnostics returns stderr tail + error text joined, for error reporting
// and rate-limit detection. It never includes the model's own response.
func (r Result) Diagnostics() string {
	parts := []string{}
	if r.ErrorText != "" {
		parts = append(parts, r.ErrorText)
	}
	if r.GotResult && r.Status != "" && !strings.EqualFold(r.Status, "SUCCESS") {
		parts = append(parts, "status="+r.Status)
		if r.Response != "" && len(r.Response) < 2000 {
			parts = append(parts, r.Response)
		}
	}
	parts = append(parts, r.Stderr...)
	return strings.Join(parts, "\n")
}

// MaxPromptBytes keeps the prompt below Linux' MAX_ARG_STRLEN (128 KiB).
const MaxPromptBytes = 120 * 1024

// BuildArgs constructs the agy argv (without the binary).
func BuildArgs(o Options) []string {
	prompt := TruncateMiddle(o.Prompt, MaxPromptBytes)
	args := []string{"-p", prompt, "--output-format", "stream-json", "--disable-slash-commands"}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	if o.Mode != "" {
		args = append(args, "--mode", o.Mode)
	}
	if o.Conversation != "" {
		args = append(args, "--conversation", o.Conversation)
	}
	if o.PrintTimeout > 0 {
		args = append(args, "--print-timeout", formatDuration(o.PrintTimeout))
	}
	if o.SkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	return append(args, o.ExtraArgs...)
}

func formatDuration(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	return d.String()
}

// TruncateMiddle shortens s to at most max bytes keeping head and tail.
func TruncateMiddle(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	marker := "\n\n…[truncated by orbit]…\n\n"
	keep := max - len(marker)
	if keep < 2 {
		return s[:max]
	}
	head := keep * 2 / 3
	tail := keep - head
	return validUTF8Prefix(s[:head]) + marker + validUTF8Suffix(s[len(s)-tail:])
}

func validUTF8Prefix(s string) string {
	for len(s) > 0 && !isUTF8Boundary(s, len(s)) {
		s = s[:len(s)-1]
	}
	return s
}

func validUTF8Suffix(s string) string {
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return s
}

func isUTF8Boundary(s string, i int) bool {
	// i == len(s): check that the last rune is complete.
	j := i - 1
	for j >= 0 && s[j]&0xC0 == 0x80 {
		j--
	}
	if j < 0 {
		return false
	}
	c := s[j]
	need := 1
	switch {
	case c&0x80 == 0:
		need = 1
	case c&0xE0 == 0xC0:
		need = 2
	case c&0xF0 == 0xE0:
		need = 3
	case c&0xF8 == 0xF0:
		need = 4
	}
	return i-j == need
}

// FindBinary locates the official agy binary.
func FindBinary() (string, error) {
	if p := os.Getenv("ORBIT_AGY_BIN"); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	for _, c := range []string{
		filepath.Join(home, ".gemini", "bin", "agy"),
		filepath.Join(home, ".local", "bin", "agy"),
		"/usr/local/bin/agy",
	} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return c, nil
		}
	}
	return "", errors.New("`agy` binary not found (set ORBIT_AGY_BIN or add it to PATH)")
}

// Run executes agy, streams parsed events to onEvent (called from a single
// goroutine, in order) and returns the aggregated result. Cancelling ctx kills
// the whole process group (SIGTERM, then SIGKILL after KillGrace).
func Run(ctx context.Context, o Options, onEvent func(Event)) (Result, error) {
	if onEvent == nil {
		onEvent = func(Event) {}
	}
	bin := o.Binary
	if bin == "" {
		b, err := FindBinary()
		if err != nil {
			return Result{}, err
		}
		bin = b
	}
	grace := o.KillGrace
	if grace <= 0 {
		grace = 3 * time.Second
	}

	start := time.Now()
	cmd, outR, errR, err := startProcess(bin, o)
	if err != nil {
		return Result{}, err
	}
	pgid := cmd.Process.Pid

	acc := &runAccumulator{
		rawLog:  o.RawLog,
		onEvent: onEvent,
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		readLines(outR, func(b []byte) {
			for _, e := range ParseLine(b) {
				acc.emit(e)
			}
		})
	}()
	go func() {
		defer wg.Done()
		readLines(errR, func(b []byte) {
			s := strings.TrimRight(string(b), "\r\n")
			if strings.TrimSpace(s) != "" {
				acc.emit(Event{Kind: KindStderr, Text: s})
			}
		})
	}()
	readersDone := make(chan struct{})
	go func() { wg.Wait(); close(readersDone) }()

	canceled, waitErr := waitProcessGroup(ctx, cmd, pgid, grace, readersDone, &outR, &errR)
	closeErr := errors.Join(closePipe(&outR), closePipe(&errR))

	res := acc.finish(o.Model, start, canceled, waitErr)
	if ctx.Err() != nil {
		res.Canceled = true
		return res, errors.Join(ctx.Err(), closeErr)
	}
	if !res.OK() {
		msg := strings.TrimSpace(res.Diagnostics())
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return res, fmt.Errorf("agy failed (exit=%d status=%q): %s", res.ExitCode, res.Status, msg)
	}
	if closeErr != nil {
		return res, closeErr
	}
	return res, nil
}

func startProcess(bin string, o Options) (*exec.Cmd, *os.File, *os.File, error) {
	cmd := exec.Command(bin, BuildArgs(o)...)
	cmd.Dir = o.Dir
	cmd.Env = append(os.Environ(), o.Env...)
	cmd.Stdin = nil // /dev/null: agy must never wait for input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, errors.Join(err, closePipe(&outR), closePipe(&outW))
	}
	cmd.Stdout = outW
	cmd.Stderr = errW

	if err := cmd.Start(); err != nil {
		return nil, nil, nil, errors.Join(
			fmt.Errorf("start agy: %w", err),
			closePipe(&outR), closePipe(&outW), closePipe(&errR), closePipe(&errW),
		)
	}
	if err := errors.Join(closePipe(&outW), closePipe(&errW)); err != nil {
		KillGroup(cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return nil, nil, nil, errors.Join(err, closePipe(&outR), closePipe(&errR))
	}
	return cmd, outR, errR, nil
}

func waitProcessGroup(ctx context.Context, cmd *exec.Cmd, pgid int, grace time.Duration, readersDone <-chan struct{}, outR, errR **os.File) (bool, error) {
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var waitErr error
	exited := false
	termSent := false
	canceled := false
	var killTimer <-chan time.Time
	for !exited {
		select {
		case <-ctx.Done():
			if !termSent {
				termSent = true
				canceled = true
				KillGroup(pgid, syscall.SIGTERM)
				killTimer = time.After(grace)
			}
		case <-killTimer:
			KillGroup(pgid, syscall.SIGKILL)
			killTimer = nil
		case waitErr = <-waitCh:
			exited = true
		}
	}
	// The leader exited; give readers a moment to drain, then make sure no
	// descendant keeps the pipes (or the CPU) busy.
	select {
	case <-readersDone:
	case <-time.After(2 * time.Second):
		KillGroup(pgid, syscall.SIGKILL)
		select {
		case <-readersDone:
		case <-time.After(time.Second):
			_ = closePipe(outR)
			_ = closePipe(errR)
			<-readersDone
		}
	}
	KillGroup(pgid, syscall.SIGKILL) // reap stragglers; ESRCH is fine
	return canceled, waitErr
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

type runAccumulator struct {
	mu      sync.Mutex
	res     Result
	text    strings.Builder
	stderrQ []string
	rawLog  io.Writer
	logErr  bool
	onEvent func(Event)
}

func (a *runAccumulator) emit(e Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rawLog != nil && !a.logErr {
		var err error
		if e.Kind == KindStderr {
			_, err = fmt.Fprintf(a.rawLog, "[stderr] %s\n", e.Text)
		} else if e.Raw != "" {
			_, err = fmt.Fprintln(a.rawLog, e.Raw)
		}
		if err != nil {
			a.logErr = true
		}
	}
	switch e.Kind {
	case KindInit:
		if e.ConversationID != "" {
			a.res.ConversationID = e.ConversationID
		}
	case KindText:
		a.text.WriteString(e.Text)
	case KindResult:
		a.res.GotResult = true
		a.res.Status = e.Status
		a.res.Response = e.Response
		a.res.Usage = e.Usage
		if e.ErrorText != "" {
			a.res.ErrorText = e.ErrorText
		}
		if e.ConversationID != "" {
			a.res.ConversationID = e.ConversationID
		}
	case KindError:
		if a.res.ErrorText == "" {
			a.res.ErrorText = e.ErrorText
		}
	case KindStderr:
		a.stderrQ = append(a.stderrQ, e.Text)
		if len(a.stderrQ) >= 256 {
			copy(a.stderrQ, a.stderrQ[len(a.stderrQ)-200:])
			clear(a.stderrQ[200:])
			a.stderrQ = a.stderrQ[:200]
		}
	}
	if a.res.ConversationID == "" && e.ConversationID != "" {
		a.res.ConversationID = e.ConversationID
	}
	a.onEvent(e)
}

func (a *runAccumulator) finish(model string, start time.Time, canceled bool, waitErr error) Result {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.res.Model = model
	a.res.Duration = time.Since(start)
	a.res.Canceled = canceled
	if len(a.stderrQ) > 200 {
		copy(a.stderrQ, a.stderrQ[len(a.stderrQ)-200:])
		clear(a.stderrQ[200:])
		a.stderrQ = a.stderrQ[:200]
	}
	a.res.Stderr = a.stderrQ
	if a.res.Response == "" {
		a.res.Response = a.text.String()
	}
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			a.res.ExitCode = ee.ExitCode()
		} else {
			a.res.ExitCode = -1
		}
	}
	return a.res
}

// KillGroup sends sig to the whole process group led by pgid.
func KillGroup(pgid int, sig syscall.Signal) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, sig)
}

func readLines(r io.Reader, fn func([]byte)) {
	br := bufio.NewReaderSize(r, 256*1024)
	var spill bytes.Buffer
	for {
		frag, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			spill.Write(frag)
			continue
		}
		var line []byte
		if spill.Len() > 0 {
			spill.Write(frag)
			line = spill.Bytes()
			spill.Reset()
		} else {
			line = frag
		}
		if len(line) > 0 {
			fn(line)
		}
		if err != nil {
			return
		}
	}
}

// ListModels runs `agy models` and returns (id, label) pairs.
func ListModels(ctx context.Context, bin string) ([][2]string, error) {
	if bin == "" {
		b, err := FindBinary()
		if err != nil {
			return nil, err
		}
		bin = b
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "models")
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { KillGroup(cmd.Process.Pid, syscall.SIGKILL); return nil }
	out, err := cmd.Output()
	if cmd.Process != nil {
		KillGroup(cmd.Process.Pid, syscall.SIGKILL)
	}
	models := ParseModels(string(out))
	if len(models) == 0 && err != nil {
		return nil, err
	}
	return models, nil
}

// ParseModels parses `agy models` output ("id<TAB>Label" per line).
func ParseModels(out string) [][2]string {
	var models [][2]string
	for _, ln := range strings.Split(out, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "Fetching") {
			continue
		}
		parts := strings.SplitN(ln, "\t", 2)
		id := strings.TrimSpace(parts[0])
		if id == "" || strings.ContainsAny(id, " :") {
			continue
		}
		label := id
		if len(parts) == 2 {
			label = strings.TrimSpace(parts[1])
		}
		models = append(models, [2]string{id, label})
	}
	return models
}

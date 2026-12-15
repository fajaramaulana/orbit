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

// Options configures one non-interactive coding-agent CLI invocation.
type Options struct {
	Provider        string        // provider name (agy|claude|codex|gemini; auto-detected when empty)
	Binary          string        // path to provider CLI binary (auto-resolved when empty)
	Dir             string        // working directory (the target repo)
	Prompt          string        // full prompt text (role prompt + context)
	Model           string        // --model
	Effort          string        // --effort (low|medium|high|xhigh|max)
	Mode            string        // --mode (accept-edits|auto|plan); empty = provider default
	Conversation    string        // --conversation / --resume <id>; empty = new conversation
	PrintTimeout    time.Duration // --print-timeout (when supported)
	SkipPermissions bool          // --dangerously-skip-permissions / --yolo (opt-in only)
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
	if r.GotResult && r.Status != "" && !strings.EqualFold(r.Status, "SUCCESS") && !strings.EqualFold(r.Status, "OK") {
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

// BuildArgs constructs the CLI argv (without the binary).
// Defaults to the agy provider when o.Provider is empty for backward compatibility.
func BuildArgs(o Options) []string {
	if o.Provider != "" {
		if p, ok := GetProvider(o.Provider); ok {
			return p.BuildArgs(o)
		}
	}
	return (&agyProvider{}).BuildArgs(o)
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
		return validUTF8Prefix(s[:max])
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

// ErrToSGuardrail is returned when options, binary, or environment attempt to
// bypass official Gemini CLI / API paths, auth, TLS, or quota/rate limits.
var ErrToSGuardrail = errors.New("tos/official-path guardrail violation")

var disallowedExtraFlags = map[string]bool{
	"api-url":              true,
	"base-url":             true,
	"endpoint":             true,
	"api-endpoint":         true,
	"private-endpoint":     true,
	"custom-endpoint":      true,
	"gemini-api-base":      true,
	"google-api-base":      true,
	"code-assist-endpoint": true,
	"vertex-endpoint":      true,
	"scrape":               true,
	"scraping":             true,
	"no-auth":              true,
	"skip-auth":            true,
	"bypass-auth":          true,
	"disable-auth":         true,
	"bypass-quota":         true,
	"ignore-quota":         true,
	"skip-quota":           true,
	"ignore-rate-limit":    true,
	"no-rate-limit":        true,
	"rotate-keys":          true,
	"key-pool":             true,
	"multi-key":            true,
	"key-rotation":         true,
	"spoof-user-agent":     true,
	"cookie":               true,
	"session-cookie":       true,
	"insecure":             true,
	"tls-skip-verify":      true,
	"skip-tls-verify":      true,
	"no-verify-ssl":        true,
}

// ValidateBinaryName verifies that bin's base name refers to an official
// supported CLI binary (or test fake-<provider>).
func ValidateBinaryName(bin string) error {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return errors.New("empty binary path")
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(bin), ".exe"))
	if !isOfficialBinaryName(base) {
		return fmt.Errorf("%w: unofficial binary %q (only official provider CLIs are permitted)", ErrToSGuardrail, filepath.Base(bin))
	}
	return nil
}

// ValidateBinaryForProvider verifies that bin matches the given provider's official
// binary names and points to an executable file.
func ValidateBinaryForProvider(prov Provider, bin string) error {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return fmt.Errorf("empty %s binary path", prov.Name())
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(bin), ".exe"))
	matched := false
	for _, bn := range prov.BinaryNames() {
		bnLow := strings.ToLower(bn)
		if base == bnLow || base == "fake-"+bnLow || strings.HasPrefix(base, bnLow+"-") {
			matched = true
			break
		}
	}
	if !matched {
		return fmt.Errorf("%w: binary %q does not match official %s CLI (%s)", ErrToSGuardrail, filepath.Base(bin), prov.Name(), strings.Join(prov.BinaryNames(), "/"))
	}
	return validateExecutablePath(prov.Name(), bin)
}

// ValidateBinary verifies that bin points to an executable official provider
// CLI binary (or test fake-*), rejecting scraping or unofficial binaries.
func ValidateBinary(bin string) error {
	if err := ValidateBinaryName(bin); err != nil {
		return err
	}
	return validateExecutablePath("agent", strings.TrimSpace(bin))
}

func validateExecutablePath(label, bin string) error {
	if !filepath.IsAbs(bin) && !strings.ContainsRune(bin, filepath.Separator) {
		resolved, err := exec.LookPath(bin)
		if err != nil {
			return fmt.Errorf("%s binary %q: %w", label, bin, err)
		}
		bin = resolved
	}
	st, err := os.Stat(bin)
	if err != nil {
		return fmt.Errorf("%s binary %q: %w", label, bin, err)
	}
	if st.IsDir() {
		return fmt.Errorf("%s binary %q is a directory", label, bin)
	}
	if st.Mode()&0o111 == 0 {
		return fmt.Errorf("%s binary %q is not executable", label, bin)
	}
	return nil
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

func getenv(k string) string {
	return os.Getenv(k)
}

func isOfficialBinaryName(base string) bool {
	for _, name := range RegisteredProviders() {
		p, ok := GetProvider(name)
		if !ok {
			continue
		}
		for _, bn := range p.BinaryNames() {
			bnLow := strings.ToLower(bn)
			if base == bnLow || base == "fake-"+bnLow || strings.HasPrefix(base, bnLow+"-") {
				return true
			}
		}
	}
	return base == "agy" || base == "gemini" || base == "claude" || base == "codex" ||
		base == "fake-agy" || base == "fake-gemini" || base == "fake-claude" || base == "fake-codex" ||
		strings.HasPrefix(base, "agy-") || strings.HasPrefix(base, "gemini-") ||
		strings.HasPrefix(base, "claude-") || strings.HasPrefix(base, "codex-")
}

// ValidateOptions enforces official CLI/API usage, failing fast on private
// endpoint overrides, scraping flags, TLS-bypass, or auth/quota bypasses.
func ValidateOptions(o Options) error {
	if o.Binary != "" {
		if o.Provider != "" {
			if p, ok := GetProvider(o.Provider); ok {
				if err := p.ValidateBinary(o.Binary); err != nil {
					return err
				}
			} else if err := ValidateBinary(o.Binary); err != nil {
				return err
			}
		} else if err := ValidateBinary(o.Binary); err != nil {
			return err
		}
	}
	if err := validateExtraArgs(o.ExtraArgs); err != nil {
		return err
	}
	if err := validateEnvSlice(os.Environ()); err != nil {
		return err
	}
	return validateEnvSlice(o.Env)
}

func validateExtraArgs(args []string) error {
	for _, arg := range args {
		name := strings.TrimSpace(arg)
		if !strings.HasPrefix(name, "-") {
			continue
		}
		name = strings.TrimLeft(name, "-")
		if k, _, ok := strings.Cut(name, "="); ok {
			name = k
		}
		if disallowedExtraFlags[strings.ToLower(name)] {
			return fmt.Errorf("%w: disallowed flag %q (official Gemini CLI/API paths and auth/quota limits must not be bypassed)", ErrToSGuardrail, arg)
		}
	}
	return nil
}

// ValidateEnv checks an environment slice for ToS/official-path violations.
func ValidateEnv(env []string) error {
	return validateEnvSlice(env)
}

func validateEnvSlice(env []string) error {
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		ku := strings.ToUpper(strings.TrimSpace(k))
		vu := strings.TrimSpace(v)
		if vu == "" {
			continue
		}
		if ku == "NODE_TLS_REJECT_UNAUTHORIZED" && (vu == "0" || strings.EqualFold(vu, "false")) {
			return fmt.Errorf("%w: NODE_TLS_REJECT_UNAUTHORIZED=%s is forbidden", ErrToSGuardrail, vu)
		}
		switch ku {
		case "GEMINI_API_KEYS", "GOOGLE_API_KEYS", "API_KEY_POOL", "ROTATE_API_KEYS", "AGY_API_KEYS",
			"ANTHROPIC_API_KEYS", "CLAUDE_API_KEYS", "OPENAI_API_KEYS", "CODEX_API_KEYS":
			return fmt.Errorf("%w: multi-key rotation/pool env %s is forbidden (use a single official credential)", ErrToSGuardrail, ku)
		case "GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENAI_API_KEY", "AGY_API_KEY",
			"ANTHROPIC_API_KEY", "CLAUDE_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY":
			if strings.ContainsAny(vu, ",; \t\r\n") {
				return fmt.Errorf("%w: multi-key value in %s is forbidden (use a single official credential)", ErrToSGuardrail, ku)
			}
		case "GEMINI_AUTH_BYPASS", "AGY_BYPASS_AUTH", "AGY_BYPASS_QUOTA", "GEMINI_BYPASS_QUOTA", "GEMINI_SCRAPE", "AGY_SCRAPE",
			"CLAUDE_BYPASS_AUTH", "CLAUDE_BYPASS_QUOTA", "CLAUDE_SCRAPE", "CODEX_BYPASS_AUTH", "CODEX_BYPASS_QUOTA", "CODEX_SCRAPE":
			if vu != "0" && !strings.EqualFold(vu, "false") {
				return fmt.Errorf("%w: bypass/scraping env %s is forbidden", ErrToSGuardrail, ku)
			}
		}
		if isUnofficialEndpointEnv(ku) {
			return fmt.Errorf("%w: unofficial endpoint override %s is forbidden", ErrToSGuardrail, ku)
		}
	}
	return nil
}

func isUnofficialEndpointEnv(ku string) bool {
	prefixes := []string{
		"GEMINI_", "GOOGLE_GEMINI_", "AGY_", "ANTIGRAVITY_", "CODE_ASSIST_", "CLOUD_CODE_", "CLOUDCODE_", "GOOGLE_API_",
		"ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_",
	}
	suffixes := []string{"_BASE_URL", "_API_URL", "_API_BASE", "_ENDPOINT"}
	for _, p := range prefixes {
		if !strings.HasPrefix(ku, p) {
			continue
		}
		for _, s := range suffixes {
			if strings.HasSuffix(ku, s) {
				return true
			}
		}
	}
	return false
}

// FindBinary locates the official agy binary.
func FindBinary() (string, error) {
	return (&agyProvider{}).FindBinary()
}

// Run executes the resolved provider CLI, streams parsed events to onEvent (called
// from a single goroutine, in order) and returns the aggregated result. Cancelling
// ctx kills the whole process group (SIGTERM, then SIGKILL after KillGrace).
func Run(ctx context.Context, o Options, onEvent func(Event)) (Result, error) {
	if onEvent == nil {
		onEvent = func(Event) {}
	}
	if err := ValidateOptions(o); err != nil {
		return Result{}, err
	}
	prov, bin, err := ResolveProvider(o.Provider, o.Binary)
	if err != nil {
		return Result{}, err
	}
	grace := o.KillGrace
	if grace <= 0 {
		grace = 3 * time.Second
	}

	start := time.Now()
	args := prov.BuildArgs(o)
	cmd, outR, errR, err := startProcess(prov.Name(), bin, args, o)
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
			for _, e := range prov.ParseLine(b) {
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
		return res, fmt.Errorf("%s failed (exit=%d status=%q): %s", prov.Name(), res.ExitCode, res.Status, msg)
	}
	if closeErr != nil {
		return res, closeErr
	}
	return res, nil
}

func startProcess(provName, bin string, args []string, o Options) (*exec.Cmd, *os.File, *os.File, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = o.Dir
	cmd.Env = append(os.Environ(), o.Env...)
	cmd.Stdin = nil // /dev/null: agent CLI must never wait for input
	setNewSession(cmd)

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
			fmt.Errorf("start %s: %w", provName, err),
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
	var killTimer *time.Timer
	var killCh <-chan time.Time
	for !exited {
		select {
		case <-ctx.Done():
			if !termSent {
				termSent = true
				canceled = true
				KillGroup(pgid, syscall.SIGTERM)
				killTimer = time.NewTimer(grace)
				killCh = killTimer.C
			}
		case <-killCh:
			KillGroup(pgid, syscall.SIGKILL)
			killTimer.Stop()
			killCh = nil
		case waitErr = <-waitCh:
			exited = true
		}
	}
	if killTimer != nil {
		killTimer.Stop()
	}
	// The leader exited; give readers a moment to drain, then make sure no
	// descendant keeps the pipes (or the CPU) busy.
	drainTimer := time.NewTimer(2 * time.Second)
	select {
	case <-readersDone:
		drainTimer.Stop()
	case <-drainTimer.C:
		KillGroup(pgid, syscall.SIGKILL)
		forceTimer := time.NewTimer(time.Second)
		select {
		case <-readersDone:
			forceTimer.Stop()
		case <-forceTimer.C:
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

const (
	// MaxLineBytes bounds a single NDJSON/stderr line buffered in readLines.
	MaxLineBytes      = 8 << 20
	maxSpillRetainCap = 512 * 1024
)

func readLines(r io.Reader, fn func([]byte)) {
	br := bufio.NewReaderSize(r, 256*1024)
	var spill bytes.Buffer
	overflowed := false
	for {
		frag, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			if !overflowed {
				if spill.Len()+len(frag) > MaxLineBytes {
					if rem := MaxLineBytes - spill.Len(); rem > 0 {
						spill.Write(frag[:rem])
					}
					overflowed = true
				} else {
					spill.Write(frag)
				}
			}
			continue
		}
		var line []byte
		if spill.Len() > 0 || overflowed {
			if !overflowed {
				if spill.Len()+len(frag) > MaxLineBytes {
					if rem := MaxLineBytes - spill.Len(); rem > 0 {
						spill.Write(frag[:rem])
					}
				} else {
					spill.Write(frag)
				}
			}
			line = spill.Bytes()
		} else {
			line = frag
		}
		if len(line) > 0 {
			fn(line)
		}
		if spill.Cap() > maxSpillRetainCap {
			spill = bytes.Buffer{}
		} else {
			spill.Reset()
		}
		overflowed = false
		if err != nil {
			return
		}
	}
}

// ListModels runs `agy models` and returns (id, label) pairs.
func ListModels(ctx context.Context, bin string) ([][2]string, error) {
	return listAgyModels(ctx, bin)
}

func listAgyModels(ctx context.Context, bin string) ([][2]string, error) {
	if err := validateEnvSlice(os.Environ()); err != nil {
		return nil, err
	}
	if bin == "" {
		b, err := FindBinary()
		if err != nil {
			return nil, err
		}
		bin = b
	} else if err := ValidateBinary(bin); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "models")
	cmd.Stdin = nil
	setNewSession(cmd)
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

// UpdateCLI runs `agy update` on the official local agy binary.
func UpdateCLI(ctx context.Context, bin string) (string, error) {
	return updateAgyCLI(ctx, bin)
}

func updateAgyCLI(ctx context.Context, bin string) (string, error) {
	if err := validateEnvSlice(os.Environ()); err != nil {
		return "", err
	}
	if bin == "" {
		b, err := FindBinary()
		if err != nil {
			return "", err
		}
		bin = b
	} else if err := ValidateBinary(bin); err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, "update")
	cmd.Stdin = nil
	setNewSession(cmd)
	cmd.Cancel = func() error { KillGroup(cmd.Process.Pid, syscall.SIGKILL); return nil }
	out, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		KillGroup(cmd.Process.Pid, syscall.SIGKILL)
	}
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			return text, fmt.Errorf("agy update: %s (%w)", text, err)
		}
		return "", fmt.Errorf("agy update: %w", err)
	}
	return text, nil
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

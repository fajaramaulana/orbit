package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/verifier"
)

type bashAttachment struct {
	Command string
	Output  string
}

type planProgressCache struct {
	sessionID     string
	modTimeNano   int64
	size          int64
	completedIter int
	writeGen      uint64
	prog          PlanProgress
	valid         bool
}

// Engine drives the 5-phase state machine. All public methods are
// non-blocking and safe to call from the UI goroutine; progress is reported
// through Events().
type Engine struct {
	repo        RepoInfo
	vplan       verifier.Plan
	provider    runner.Provider
	providerBin string
	providerErr error
	events      chan Msg

	root       context.Context
	rootCancel context.CancelFunc

	mu                sync.Mutex
	cfg               Config
	sess              *Session
	execMode          ExecMode
	directConv        string
	askConv           string
	lastDirectMode    ExecMode
	lastDirectPrompt  string
	lastDirectModel   string
	customCmds        []CustomCommand
	skills            []Skill
	phase             Phase
	busy              bool
	job               string
	cancel            context.CancelFunc
	jobDone           chan struct{}
	jobStart          time.Time
	curModel          string
	activeRole        string
	verify            string
	verdict           string
	await             InputMode
	warned            map[string]bool
	rateLimited       map[string]bool
	rateLimitedUntil  map[string]time.Time
	rateLimitAttempts map[string]int
	steerQueue        []string
	immediateSteer    string
	steerRequested    bool
	bashCtxs          []bashAttachment
	pinnedFiles       []string
	agents            []AgentActivity
	agentSeq          int
	tokens            int
	lastInputTokens   int
	savedBytes        int
	telemetry         SessionTelemetry
	lastVerifyOut     string
	lastVerifySummary string
	telegramNotify    func(context.Context, string) error
	prDeps            *PRWorkflowDeps
	planCache         planProgressCache
	memoryTimeout     time.Duration
	instinctTimeout   time.Duration
	sleepFunc         func(ctx context.Context, d time.Duration) error
	runFunc           func(ctx context.Context, o runner.Options, onEvent func(runner.Event)) (runner.Result, error)
	listenerMu        sync.RWMutex
	listeners         []func(Msg)
}

// New creates an engine bound to cwd.
func New(cwd string, cfg Config) *Engine {
	cfg.normalize()
	root, cancel := context.WithCancel(context.Background())
	e := &Engine{
		repo:              DetectRepo(cwd),
		events:            make(chan Msg, 8192),
		root:              root,
		rootCancel:        cancel,
		cfg:               cfg,
		execMode:          ModeLoop,
		phase:             PhaseIdle,
		verify:            "-",
		verdict:           "-",
		warned:            map[string]bool{},
		rateLimited:       map[string]bool{},
		rateLimitedUntil:  map[string]time.Time{},
		rateLimitAttempts: map[string]int{},
		sleepFunc:         sleepCtx,
		runFunc:           runner.Run,
	}
	e.vplan = verifier.DetectWithOverride(e.repo.Cwd, cfg.VerifyCmdForRepo(e.repo))
	e.customCmds, _ = LoadCustomCommands(CommandsDir())
	e.skills, _ = LoadSkills(SkillsDir())
	e.resolveProviderLocked()
	e.writeStatusFile(e.Snapshot())
	return e
}

func (e *Engine) resolveProviderLocked() {
	e.provider = nil
	e.providerBin = ""
	e.providerErr = nil

	provName := strings.ToLower(strings.TrimSpace(e.cfg.Provider))
	effBin := e.cfg.EffectiveBinaryFor(provName)
	if effBin != "" {
		if provName != "" {
			if p, ok := runner.GetProvider(provName); ok {
				e.provider = p
				e.providerBin = effBin
			} else {
				e.providerErr = fmt.Errorf("unknown provider %q (available: %s)", provName, strings.Join(runner.RegisteredProviders(), ", "))
			}
		} else {
			e.provider = runner.InferProviderFromBinary(effBin)
			e.providerBin = effBin
		}
	} else if provName != "" {
		if p, ok := runner.GetProvider(provName); ok {
			e.provider = p
			e.providerBin, e.providerErr = p.FindBinary()
		} else {
			e.providerErr = fmt.Errorf("unknown provider %q (available: %s)", provName, strings.Join(runner.RegisteredProviders(), ", "))
		}
	} else {
		e.provider, e.providerBin, e.providerErr = runner.AutoDetectProvider()
	}

	if e.provider != nil {
		e.cfg.ApplyProviderDefaults(e.provider, false)
	} else {
		if agy, ok := runner.GetProvider("agy"); ok {
			e.provider = agy
		}
	}
}

func sessionHasConversations(s *Session) bool {
	if s == nil {
		return false
	}
	return s.ConvInterviewer != "" || s.ConvPlanner != "" || s.ConvCoder != "" ||
		s.ConvDirect != "" || s.ConvAsk != ""
}

func (e *Engine) resetProviderStateLocked(newProv string) {
	e.directConv = ""
	e.askConv = ""
	clear(e.rateLimited)
	clear(e.rateLimitedUntil)
	clear(e.rateLimitAttempts)
	if e.sess != nil {
		e.sess.ConvInterviewer = ""
		e.sess.ConvPlanner = ""
		e.sess.ConvCoder = ""
		e.sess.ConvDirect = ""
		e.sess.ConvAsk = ""
		e.sess.CoderConvIter = 0
		e.sess.Provider = newProv
		_ = e.sess.Save()
	}
}

// Events is the stream of UI messages.
func (e *Engine) Events() <-chan Msg { return e.events }

// Repo returns repository info.
func (e *Engine) Repo() RepoInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.repo
}

// RepoFiles lists non-ignored repository files for @file autocomplete.
func (e *Engine) RepoFiles() []string {
	r := e.Repo()
	return ListRepoFiles(r.Cwd, r.IsGit)
}

// EnqueueSteering adds a mid-run steering / follow-up instruction to the queue.
func (e *Engine) EnqueueSteering(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return e.SteeringLen()
	}
	e.mu.Lock()
	e.steerQueue = append(e.steerQueue, text)
	n := len(e.steerQueue)
	if e.sess != nil {
		e.sess.AppendTimeline("STEER_ENQUEUE #%d: %s", n, text)
	}
	e.mu.Unlock()
	e.info(LInfo, "📌 Queued steering #%d — will be injected into the next iteration/turn.", n)
	e.emitStatus()
	return n
}

// SteeringLen returns the number of queued steering messages.
func (e *Engine) SteeringLen() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.steerQueue)
}

func (e *Engine) drainSteering() []string {
	e.mu.Lock()
	if len(e.steerQueue) == 0 {
		e.mu.Unlock()
		return nil
	}
	out := make([]string, len(e.steerQueue))
	copy(out, e.steerQueue)
	e.steerQueue = nil
	e.mu.Unlock()
	e.emitStatus()
	return out
}

// RefreshRepo re-reads the git branch.
func (e *Engine) RefreshRepo() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.repo.RefreshBranch()
}

// VerifyPlan returns the detected verification plan.
func (e *Engine) VerifyPlan() verifier.Plan {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.vplan
}

// Config returns a copy of the config.
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// Provider returns the active runner.Provider.
func (e *Engine) Provider() runner.Provider {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.provider != nil {
		return e.provider
	}
	p, _ := runner.GetProvider("agy")
	return p
}

// ProviderName returns the active provider name (e.g. "agy", "claude", "codex", "gemini").
func (e *Engine) ProviderName() string {
	if p := e.Provider(); p != nil {
		return p.Name()
	}
	return "agy"
}

// ProviderCapabilities returns the Capabilities of the active provider.
func (e *Engine) ProviderCapabilities() runner.Capabilities {
	if p := e.Provider(); p != nil {
		return p.Capabilities()
	}
	return runner.Capabilities{}
}

// ProviderBinary returns the resolved provider CLI path (or the lookup error).
func (e *Engine) ProviderBinary() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.providerBin, e.providerErr
}

// AgyBinary is an alias for ProviderBinary kept for backward compatibility.
func (e *Engine) AgyBinary() (string, error) {
	return e.ProviderBinary()
}

// SetProvider switches the active provider, resolves its binary, updates config
// defaults, resets cross-provider session/rate-limit state, and persists config.toml.
func (e *Engine) SetProvider(name string) error {
	if e.Busy() {
		return ErrBusy
	}
	p, ok := runner.GetProvider(name)
	if !ok {
		return fmt.Errorf("unknown provider %q (available: %s)", name, strings.Join(runner.RegisteredProviders(), ", "))
	}
	bin, err := p.FindBinary()
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.busy {
		e.mu.Unlock()
		return ErrBusy
	}
	oldProv := ""
	if e.provider != nil {
		oldProv = e.provider.Name()
	}
	e.provider = p
	e.providerBin = bin
	e.providerErr = nil
	e.cfg.Provider = p.Name()
	e.cfg.ProviderBin = ""
	e.cfg.ApplyProviderDefaults(p, true)
	if !strings.EqualFold(oldProv, p.Name()) {
		e.resetProviderStateLocked(p.Name())
	}
	cfgCopy := e.cfg
	e.mu.Unlock()
	err = SaveConfig(cfgCopy)
	e.emitStatus()
	return err
}

// Busy reports whether a job is running.
func (e *Engine) Busy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.busy
}

// Snapshot returns current state.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked()
}

func (e *Engine) snapshotLocked() Snapshot {
	mode := e.execMode
	if mode == "" {
		mode = ModeLoop
	}
	win := e.cfg.ContextWindow
	if win <= 0 {
		win = 200000
	}
	var provName string
	var caps runner.Capabilities
	if e.provider != nil {
		provName = e.provider.Name()
		caps = e.provider.Capabilities()
	} else {
		provName = "agy"
	}
	s := Snapshot{
		Phase:            e.phase,
		ExecMode:         mode,
		Provider:         provName,
		Capabilities:     caps,
		Model:            e.curModel,
		ActiveRole:       e.activeRole,
		Heavy:            e.cfg.HeavyModel,
		Fast:             e.cfg.FastModel,
		Verify:           e.verify,
		Verdict:          e.verdict,
		Busy:             e.busy,
		Job:              e.job,
		MaxIter:          e.cfg.MaxIter,
		Tokens:           e.tokens,
		ContextTokens:    e.lastInputTokens,
		ContextWindow:    win,
		QueueLen:         len(e.steerQueue),
		BashCount:        len(e.bashCtxs),
		PinnedCount:      len(e.pinnedFiles),
		Caveman:          e.cfg.Caveman,
		TokenCompress:    e.cfg.TokenCompress,
		Effort:           e.cfg.Effort,
		EconomyMode:      e.cfg.EconomyMode,
		MemoryBackend:    e.cfg.Memory.Backend,
		SkillsEnabled:    e.cfg.Skills.IsEnabled(),
		InstinctsEnabled: e.cfg.Instincts.Enabled,
		SavedTokens:      e.savedBytes / 4,
		Agents:           append([]AgentActivity(nil), e.agents...),
		Await:            e.await,
		Status:           "idle",
	}
	if e.busy {
		s.StartedAt = e.jobStart
	}
	if e.sess != nil {
		s.SessionID = e.sess.ID
		s.SessionName = e.sess.Name
		if e.sess.Goal != nil {
			s.GoalObjective = oneLineStr(e.sess.Goal.Objective, 48)
		}
		s.Status = e.sess.Status
		s.PauseReason = e.sess.PauseReason
		s.Task = e.sess.Task
		s.Iter = e.sess.CurrentIter
		if s.Iter < e.sess.CompletedIter {
			s.Iter = e.sess.CompletedIter
		}
		s.MaxIter = e.sess.MaxIter
		s.Verify = e.sess.VerifyStatus
		s.Verdict = e.sess.Verdict
		s.StartedAt = e.sess.CreatedAt
		s.Tokens = e.sess.TotalTokens
		if e.sess.LastInputTokens > s.ContextTokens {
			s.ContextTokens = e.sess.LastInputTokens
		}
		planPath := filepath.Join(e.sess.dir, "PLAN.md")
		if st, err := os.Stat(planPath); err == nil {
			mt := st.ModTime().UnixNano()
			sz := st.Size()
			gen := planDocWriteGen.Load()
			if !e.planCache.valid ||
				e.planCache.sessionID != e.sess.ID ||
				e.planCache.modTimeNano != mt ||
				e.planCache.size != sz ||
				e.planCache.completedIter != e.sess.CompletedIter ||
				e.planCache.writeGen != gen {
				plan := e.sess.ReadDoc("PLAN.md")
				e.planCache = planProgressCache{
					sessionID:     e.sess.ID,
					modTimeNano:   mt,
					size:          sz,
					completedIter: e.sess.CompletedIter,
					writeGen:      gen,
					prog:          ParsePlanProgress(plan, e.sess.CompletedIter),
					valid:         true,
				}
			}
			s.PlanDone = e.planCache.prog.Done
			s.PlanTotal = e.planCache.prog.Total
			s.PlanCurrent = e.planCache.prog.CurrentStep
		} else {
			e.planCache = planProgressCache{}
		}
	}
	if s.ContextTokens > 0 {
		s.ContextPct = min(100, (s.ContextTokens*100)/win)
	}
	if s.Model == "" {
		s.Model = e.cfg.HeavyModel
	}
	return s
}

// ---- emission helpers ----------------------------------------------------

func (e *Engine) emit(m Msg) {
	select {
	case e.events <- m:
	case <-e.root.Done():
	}
	e.listenerMu.RLock()
	ls := append(([]func(Msg))(nil), e.listeners...)
	e.listenerMu.RUnlock()
	for _, fn := range ls {
		if fn != nil {
			fn(m)
		}
	}
}

// AddEventListener registers a non-blocking observer invoked for every emitted Msg.
func (e *Engine) AddEventListener(fn func(Msg)) {
	if fn == nil {
		return
	}
	e.listenerMu.Lock()
	e.listeners = append(e.listeners, fn)
	e.listenerMu.Unlock()
}

// Info emits an informational line to the UI/log stream.
func (e *Engine) Info(l Level, format string, a ...any) {
	e.info(l, format, a...)
}

// AddTelegramAllowedChatID appends chatID to Telegram AllowedChatIDs and persists config.toml.
func (e *Engine) AddTelegramAllowedChatID(chatID int64) error {
	e.mu.Lock()
	for _, id := range e.cfg.Telegram.AllowedChatIDs {
		if id == chatID {
			e.mu.Unlock()
			return nil
		}
	}
	e.cfg.Telegram.AllowedChatIDs = append(e.cfg.Telegram.AllowedChatIDs, chatID)
	cfgCopy := e.cfg
	e.mu.Unlock()
	return SaveConfig(cfgCopy)
}

func (e *Engine) emitStatus() {
	snap := e.Snapshot()
	e.writeStatusFile(snap)
	e.emit(StatusMsg{Snap: snap})
}

func (e *Engine) info(l Level, format string, a ...any) {
	e.emit(InfoMsg{Level: l, Text: fmt.Sprintf(format, a...)})
}

func (e *Engine) awaitMode(m InputMode, hint string) {
	e.mu.Lock()
	e.await = m
	e.mu.Unlock()
	e.emit(AwaitMsg{Mode: m, Hint: hint})
	e.emitStatus()
}

// setPhase updates the displayed phase and (when a session is active) the
// checkpointed phase.
func (e *Engine) setPhase(p Phase, title string) {
	e.mu.Lock()
	e.phase = p
	if e.sess != nil && p != PhaseIdle {
		e.sess.Phase = p
		_ = e.sess.Save()
	}
	e.mu.Unlock()
	if title != "" {
		e.emit(PhaseMsg{Phase: p, Title: title})
	}
	e.emitStatus()
}

func (e *Engine) displayPhase(p Phase) {
	e.mu.Lock()
	e.phase = p
	e.mu.Unlock()
	e.emitStatus()
}

func (e *Engine) session() *Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sess
}

// update mutates the session under lock, saves the checkpoint and emits
// status.
func (e *Engine) update(fn func(s *Session)) {
	e.mu.Lock()
	if e.sess != nil {
		fn(e.sess)
		_ = e.sess.Save()
	}
	e.mu.Unlock()
	e.emitStatus()
}

// ---- jobs ----------------------------------------------------------------

// ErrBusy is returned when a job is already running.
var ErrBusy = errors.New("a process is already running — press Ctrl+C to stop")

func (e *Engine) startJob(name string, fn func(ctx context.Context) error) error {
	e.mu.Lock()
	if e.busy {
		e.mu.Unlock()
		return ErrBusy
	}
	ctx, cancel := context.WithCancel(e.root)
	done := make(chan struct{})
	e.busy, e.job, e.cancel, e.jobDone, e.jobStart = true, name, cancel, done, time.Now()
	e.mu.Unlock()
	e.emitStatus()
	go func() {
		defer close(done)
		defer cancel()
		err := fn(ctx)
		e.mu.Lock()
		e.busy, e.job, e.cancel = false, "", nil
		e.mu.Unlock()
		if err != nil {
			e.handleJobError(err)
		}
		e.emitStatus()
	}()
	return nil
}

// Interrupt cancels the running job (killing the agy process group).
// It returns false when nothing was running.
func (e *Engine) Interrupt() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.busy || e.cancel == nil {
		return false
	}
	e.cancel()
	return true
}

// CustomCommands returns the currently loaded user slash commands.
func (e *Engine) CustomCommands() []CustomCommand {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]CustomCommand, len(e.customCmds))
	copy(out, e.customCmds)
	return out
}

// ReloadConfigAndCommands reloads config.toml, provider resolution, verifier
// detection, repo git branch, ~/.config/orbit/commands/*.md, and ~/.config/orbit/skills without restarting the TUI.
func (e *Engine) ReloadConfigAndCommands() (int, error) {
	cfg := LoadConfig()
	cmds, cmdErr := LoadCustomCommands(CommandsDir())
	skills, skillErr := LoadSkills(SkillsDir())
	e.mu.Lock()
	oldProv := ""
	if e.provider != nil {
		oldProv = e.provider.Name()
	}
	e.cfg = cfg
	e.resolveProviderLocked()
	newProv := ""
	if e.provider != nil {
		newProv = e.provider.Name()
	}
	if oldProv != "" && newProv != "" && !strings.EqualFold(oldProv, newProv) {
		e.resetProviderStateLocked(newProv)
	}
	e.repo.RefreshBranch()
	e.vplan = verifier.DetectWithOverride(e.repo.Cwd, e.cfg.VerifyCmdForRepo(e.repo))
	if cmdErr == nil {
		e.customCmds = cmds
	}
	if skillErr == nil {
		e.skills = skills
	}
	n := len(e.customCmds)
	e.mu.Unlock()
	e.emitStatus()
	return n, cmdErr
}

// AddBashContext stores the output of an inline `!command` execution so it is
// automatically attached to the next prompt sent to agy.
func (e *Engine) AddBashContext(cmd, output string) {
	compressed := e.compressIfEnabled(cmd, strings.TrimSpace(output))
	e.mu.Lock()
	e.bashCtxs = append(e.bashCtxs, bashAttachment{
		Command: strings.TrimSpace(cmd),
		Output:  runner.TruncateMiddle(compressed, 8*1024),
	})
	if len(e.bashCtxs) > 5 {
		e.bashCtxs = e.bashCtxs[len(e.bashCtxs)-5:]
	}
	e.mu.Unlock()
	e.emitStatus()
}

func (e *Engine) consumeBashContexts() string {
	e.mu.Lock()
	if len(e.bashCtxs) == 0 {
		e.mu.Unlock()
		return ""
	}
	items := make([]bashAttachment, len(e.bashCtxs))
	copy(items, e.bashCtxs)
	e.bashCtxs = nil
	e.mu.Unlock()
	e.emitStatus()

	var b strings.Builder
	b.WriteString("# LOCAL COMMAND OUTPUT (!command) FROM USER\n")
	for _, it := range items {
		out := e.compressIfEnabled(it.Command, it.Output)
		fmt.Fprintf(&b, "## $ %s\n```\n%s\n```\n\n", it.Command, out)
	}
	return strings.TrimSpace(b.String())
}

// ImmediateSteer cancels the currently running agy subprocess cleanly and
// immediately restarts the active turn/mode with the correction instruction.
func (e *Engine) ImmediateSteer(instruction string) error {
	instruction = strings.TrimSpace(instruction)
	if instruction == "" {
		return errors.New("empty steer instruction")
	}
	e.mu.Lock()
	if !e.busy || e.cancel == nil {
		provName := "agent"
		if e.provider != nil {
			provName = e.provider.Name()
		}
		e.mu.Unlock()
		return fmt.Errorf("no active %s process running for immediate steer", provName)
	}
	e.immediateSteer = instruction
	e.steerRequested = true
	if e.sess != nil {
		e.sess.AppendTimeline("IMMEDIATE_STEER: %s", instruction)
	}
	cancel := e.cancel
	e.mu.Unlock()
	e.info(LWarn, "⚡ Immediate Steer: stopping active turn and applying correction immediately…")
	cancel()
	return nil
}

func (e *Engine) consumeImmediateSteer() (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.steerRequested {
		return "", false
	}
	inst := e.immediateSteer
	e.immediateSteer = ""
	e.steerRequested = false
	return inst, true
}

// Context returns the engine's root context, which is cancelled on Shutdown.
func (e *Engine) Context() context.Context {
	if e.root == nil {
		return context.Background()
	}
	return e.root
}

// Shutdown cancels everything and waits (bounded) for the job to exit.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	done := e.jobDone
	e.steerRequested = false
	e.immediateSteer = ""
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(6 * time.Second):
		}
	}
	e.removeStatusFile()
	e.rootCancel()
}

// WaitIdle blocks until the current job (if any) finished. Used by tests.
func (e *Engine) WaitIdle(timeout time.Duration) bool {
	e.mu.Lock()
	done := e.jobDone
	e.mu.Unlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (e *Engine) pause(status, reason string) {
	e.mu.Lock()
	if e.sess != nil {
		e.sess.Status = status
		e.sess.PauseReason = reason
		_ = e.sess.Save()
		e.sess.AppendTimeline("PAUSE status=%s reason=%s", status, reason)
	}
	e.phase = PhaseIdle
	e.mu.Unlock()
}

func (e *Engine) handleJobError(err error) {
	sess := e.session()
	switch {
	case errors.Is(err, ErrRateLimited):
		var rlErr *RateLimitError
		if errors.As(err, &rlErr) && rlErr.RetryAfter > 0 {
			e.pause(StatusPaused, fmt.Sprintf("rate limit / quota exhausted (retry after %s)", rlErr.RetryAfter))
			e.info(LWarn, "⏸  Rate limit / quota detected (retry after %s) — loop PAUSED and checkpoint saved. Wait for cooldown before /resume.", rlErr.RetryAfter)
		} else {
			e.pause(StatusPaused, "rate limit / quota exhausted")
			e.info(LWarn, "⏸  Rate limit / quota detected — loop PAUSED and checkpoint saved. Continue later with /resume.")
		}
		e.runLifecycleHook(e.root, HookOnFail, StatusPaused)
		e.awaitMode(AwaitIdle, "")
	case IsFailFastError(err):
		e.info(LError, "✗ %v", err)
		e.pause(StatusPaused, err.Error())
		e.info(LWarn, "■ Stopped (fail-fast). Fix credentials, prompt, or ToS configuration before /resume.")
		e.runLifecycleHook(e.root, HookOnFail, StatusPaused)
		e.awaitMode(AwaitIdle, "")
	case errors.Is(err, context.Canceled):
		if inst, ok := e.consumeImmediateSteer(); ok && e.root.Err() == nil {
			e.handleImmediateSteerRelaunch(inst)
			return
		}
		if sess != nil && sess.Status == StatusDiscovery && sess.Phase == PhaseDiscovery {
			e.info(LWarn, "■ Stopped. You can keep answering, type /done, or start /new.")
			e.awaitMode(AwaitDiscovery, "")
			return
		}
		if sess != nil && sess.Status != StatusSuccess {
			e.pause(StatusInterrupted, "stopped by user (Ctrl+C)")
			e.info(LWarn, "■ Stopped. Checkpoint saved — run /resume to continue.")
		} else {
			e.displayPhase(PhaseIdle)
			e.info(LWarn, "■ Stopped.")
		}
		e.awaitMode(AwaitIdle, "")
	default:
		e.info(LError, "✗ %v", err)
		switch {
		case sess != nil && sess.Status == StatusDiscovery:
			e.awaitMode(AwaitDiscovery, "Try resending your answer, or type /done.")
		case sess != nil && sess.Status == StatusAwaitApprov && sess.ReadDoc("PLAN.md") != "":
			e.awaitMode(AwaitApproval, "")
		default:
			if sess != nil && sess.Status != StatusSuccess {
				e.pause(StatusPaused, err.Error())
				e.info(LDim, "Checkpoint saved — run /resume to retry.")
				e.runLifecycleHook(e.root, HookOnFail, StatusPaused)
			}
			e.displayPhase(PhaseIdle)
			e.awaitMode(AwaitIdle, "")
		}
	}
}

func (e *Engine) handleImmediateSteerRelaunch(inst string) {
	sess := e.session()
	switch {
	case sess != nil && (sess.Phase == PhaseCode || sess.Phase == PhaseVerify || sess.Phase == PhaseReview):
		e.injectSteering(max(1, sess.CurrentIter), []string{inst})
		e.update(func(s *Session) {
			s.ForceReset = true
			s.Status = StatusRunning
			s.ResumeAt = ""
		})
		_ = e.startJob("loop", e.loop)
	case sess != nil && sess.Phase == PhasePlan:
		e.info(LInfo, "⚡ Immediate Steer: revising PLAN with new instruction…")
		_ = e.startJob("plan", func(ctx context.Context) error { return e.planPhase(ctx, inst) })
	case sess != nil && sess.Phase == PhaseDiscovery:
		e.update(func(s *Session) {
			s.Status = StatusDiscovery
			s.Discovery = append(s.Discovery, Message{Role: "user", Text: inst, At: time.Now()})
		})
		_ = e.startJob("discovery", e.interview)
	default:
		mode := e.ExecMode()
		if mode == ModeLoop {
			mode = ModeDirect
		}
		_ = e.RunDirectPrompt(mode, inst, "")
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ---- agy invocation --------------------------------------------------------

type agentRun struct {
	role       prompts.Role
	agentName  string // optional display name (e.g. "subagent:research", "parallel-1")
	isSubagent bool
	taskLabel  string
	quiet      bool // suppress streaming text/tool events to main stream (used by parallel fan-out)
	model      string
	chain      []string // ordered fallback candidates; falls back to [model] when empty
	effort     string   // dynamic or explicit --effort override
	mode       string
	dir        string // optional working directory override (e.g. git worktree)
	prompt     string
	conv       string
	fallback   string // prompt used if resuming `conv` fails
	timeout    time.Duration
	log        string
	note       string
}

func (e *Engine) modelCandidates(primary string, chain []string) ([]string, time.Duration) {
	ordered := buildModelChain(primary, chain)
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	var avail []string
	var maxWait time.Duration
	for _, m := range ordered {
		if e.rateLimited[m] {
			continue
		}
		if until, ok := e.rateLimitedUntil[m]; ok {
			if now.Before(until) {
				if rem := until.Sub(now); rem > maxWait {
					maxWait = rem
				}
				continue
			}
			delete(e.rateLimitedUntil, m)
		}
		avail = append(avail, m)
	}
	return avail, maxWait
}

func (e *Engine) markRateLimited(model string, retryAfter time.Duration) time.Duration {
	if model == "" {
		return 0
	}
	e.mu.Lock()
	e.rateLimitAttempts[model]++
	attempt := e.rateLimitAttempts[model] - 1
	var cooldown time.Duration
	if retryAfter > 0 {
		cooldown = NextBackoff(attempt, retryAfter)
		e.rateLimitedUntil[model] = time.Now().Add(cooldown)
		if e.sess != nil {
			e.sess.AppendTimeline("RATE_LIMIT model=%s retry_after=%s cooldown=%s", model, retryAfter, cooldown)
		}
	} else {
		cooldown = NextBackoff(attempt, 0)
		e.rateLimited[model] = true
		if e.sess != nil {
			e.sess.AppendTimeline("RATE_LIMIT model=%s cooldown=%s", model, cooldown)
		}
	}
	e.mu.Unlock()
	return cooldown
}

func (e *Engine) resetRateLimits() {
	e.mu.Lock()
	clear(e.rateLimited)
	clear(e.rateLimitedUntil)
	clear(e.rateLimitAttempts)
	e.mu.Unlock()
}

func (e *Engine) resetRateLimitsOnResume() {
	now := time.Now()
	e.mu.Lock()
	clear(e.rateLimited)
	for m, until := range e.rateLimitedUntil {
		if !now.Before(until) {
			delete(e.rateLimitedUntil, m)
		}
	}
	for m := range e.rateLimitAttempts {
		if _, ok := e.rateLimitedUntil[m]; !ok {
			delete(e.rateLimitAttempts, m)
		}
	}
	e.mu.Unlock()
}

func (e *Engine) runAgent(ctx context.Context, a agentRun) (runner.Result, error) {
	candidates, cooldown := e.modelCandidates(a.model, a.chain)
	if len(candidates) == 0 {
		e.info(LError, "✗ All models in the fallback chain are rate-limited/exhausted.")
		return runner.Result{}, &RateLimitError{
			RetryAfter: cooldown.Round(time.Second),
			Detail:     "all models in fallback chain are rate-limited/exhausted",
		}
	}
	var lastRes runner.Result
	for i, model := range candidates {
		attempt := a
		attempt.model = model
		res, err := e.runAgentWithConvFallback(ctx, attempt)
		lastRes = res
		if err == nil {
			e.mu.Lock()
			delete(e.rateLimitAttempts, model)
			e.mu.Unlock()
			return res, nil
		}
		if ctx.Err() != nil || IsFailFastError(err) || !errors.Is(err, ErrRateLimited) {
			return res, err
		}
		var retryAfter time.Duration
		var rlErr *RateLimitError
		if errors.As(err, &rlErr) {
			retryAfter = rlErr.RetryAfter
		}
		e.mu.Lock()
		attemptIdx := e.rateLimitAttempts[model]
		e.mu.Unlock()
		e.markRateLimited(model, retryAfter)
		if i+1 < len(candidates) {
			next := candidates[i+1]
			if retryAfter > 0 {
				e.info(LWarn, "⚠ Model %s hit rate limit/quota (retry after %s) — falling back automatically to %s…", model, retryAfter, next)
			} else {
				e.info(LWarn, "⚠ Model %s hit rate limit/quota — falling back automatically to %s…", model, next)
			}
			if sleepErr := e.sleepFunc(ctx, NextBackoff(attemptIdx, 0)); sleepErr != nil {
				return res, sleepErr
			}
			continue
		}
		e.info(LError, "✗ Entire model fallback chain exhausted (%s).", strings.Join(candidates, " → "))
		return res, err
	}
	return lastRes, ErrRateLimited
}

func (e *Engine) runAgentWithConvFallback(ctx context.Context, a agentRun) (runner.Result, error) {
	res, err := e.runAgentOnce(ctx, a)
	if err != nil && a.conv != "" && a.fallback != "" && ctx.Err() == nil &&
		!IsRateLimited(res, err) && !IsFailFastError(err) && !IsAuthFailed(res, err) && !IsPolicyBlocked(res, err) {
		e.info(LWarn, "Failed to resume conversation %s — retrying with fresh condensed context…", short(a.conv))
		a.conv, a.prompt = "", a.fallback
		res, err = e.runAgentOnce(ctx, a)
	}
	return res, err
}

func (e *Engine) runAgentOnce(ctx context.Context, a agentRun) (runner.Result, error) {
	bin, binErr := e.ProviderBinary()
	if binErr != nil {
		return runner.Result{}, binErr
	}
	prov := e.Provider()
	provName := e.ProviderName()
	caps := e.ProviderCapabilities()
	cfg := e.Config()
	timeout := a.timeout
	if timeout <= 0 {
		timeout = cfg.PrintTimeoutDuration()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	guardCtx, gcancel := context.WithTimeout(runCtx, timeout+2*time.Minute)
	defer gcancel()

	e.mu.Lock()
	if e.sess != nil {
		sessProv := strings.TrimSpace(e.sess.Provider)
		if sessProv == "" && (sessionHasConversations(e.sess) || a.conv != "") {
			sessProv = "agy"
		}
		if sessProv != "" && !strings.EqualFold(sessProv, provName) {
			e.resetProviderStateLocked(provName)
			if a.fallback != "" {
				a.prompt = a.fallback
			}
			a.conv = ""
		} else if e.sess.Provider == "" {
			e.sess.Provider = provName
			_ = e.sess.Save()
		}
	}
	e.mu.Unlock()
	if !caps.Conversation && a.conv != "" {
		if a.fallback != "" {
			a.prompt = a.fallback
		}
		a.conv = ""
	}

	var logFile *os.File
	var logW io.Writer
	if s := e.session(); s != nil && a.log != "" {
		if f, err := os.OpenFile(s.LogPath(a.log), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			logFile = f
			logW = f
		}
		s.AppendTimeline("agent role=%s model=%s conv=%s log=%s", a.role, a.model, short(a.conv), a.log)
	}
	displayName := a.agentName
	if displayName == "" {
		displayName = string(a.role)
	}
	e.mu.Lock()
	if !a.quiet {
		e.curModel = a.model
		e.activeRole = displayName
	}
	runFn := e.runFunc
	e.mu.Unlock()
	agentID := e.registerAgent(AgentActivity{
		Name:       displayName,
		Role:       string(a.role),
		Model:      a.model,
		Status:     "running",
		Task:       a.taskLabel,
		IsSubagent: a.isSubagent,
		StartedAt:  time.Now(),
	})
	if !a.quiet {
		e.emit(AgentStartMsg{Role: a.role, Model: a.model, Note: a.note})
		e.emitStatus()
	}

	wd := &streamWatchdog{cancel: cancel}
	var rateHit atomic.Bool
	var authHit atomic.Bool
	var policyHit atomic.Bool
	var rateRetryNs atomic.Int64
	subagentTools := map[int]string{}
	var subMu sync.Mutex

	promptText := a.prompt
	if a.conv == "" {
		if cp := CavemanPrompt(cfg.Caveman); cp != "" {
			promptText += "\n\n---\n\n" + cp
		}
	}
	if redacted, n := RedactSecrets(promptText); n > 0 {
		promptText = redacted
		e.info(LWarn, "🔒 Redacted %d potential secret(s) from prompt before sending to %s.", n, provName)
	}
	eff := a.effort
	if eff == "" {
		eff = EffectiveEffort(cfg, a.role, false, 0, false)
	}
	if ModelHasEffortSuffix(a.model) || !caps.Effort {
		eff = ""
	}
	mode := a.mode
	if !caps.Mode {
		mode = ""
	}
	printTimeout := timeout
	if !caps.PrintTimeout {
		printTimeout = 0
	}
	workDir := a.dir
	if workDir == "" {
		workDir = e.Repo().Cwd
	}
	opts := runner.Options{
		Provider:        provName,
		Binary:          bin,
		Dir:             workDir,
		Prompt:          promptText,
		Model:           a.model,
		Effort:          eff,
		Mode:            mode,
		Conversation:    a.conv,
		PrintTimeout:    printTimeout,
		SkipPermissions: cfg.SkipPermissions,
		RawLog:          logW,
	}
	_ = prov
	res, err := runFn(guardCtx, opts, func(ev runner.Event) {
		switch ev.Kind {
		case runner.KindStderr:
			if strings.Contains(ev.Text, "--mode") && strings.Contains(ev.Text, "not available") {
				e.warnOnce("mode", "%s: %s", provName, strings.TrimSpace(ev.Text))
			}
			switch {
			case LooksAuthFailed(ev.Text):
				authHit.Store(true)
				cancel()
			case LooksPolicyBlocked(ev.Text):
				policyHit.Store(true)
				cancel()
			case LooksRateLimited(ev.Text):
				if d, ok := ParseRetryAfter(ev.Text); ok && int64(d) > rateRetryNs.Load() {
					rateRetryNs.Store(int64(d))
				}
				rateHit.Store(true)
				cancel()
			}
		case runner.KindError:
			switch {
			case LooksAuthFailed(ev.ErrorText):
				authHit.Store(true)
				cancel()
			case LooksPolicyBlocked(ev.ErrorText):
				policyHit.Store(true)
				cancel()
			case LooksRateLimited(ev.ErrorText):
				if d, ok := ParseRetryAfter(ev.ErrorText); ok && int64(d) > rateRetryNs.Load() {
					rateRetryNs.Store(int64(d))
				}
				rateHit.Store(true)
				cancel()
			}
		case runner.KindToolStart:
			wd.onTool(ev.Tool)
			if ev.Tool != nil {
				e.updateAgentTool(agentID, ev.Tool.Name)
				if sc, ok := ev.Tool.AsSubagent(a.model); ok {
					cid := e.registerAgent(AgentActivity{
						Name:       "subagent:" + sc.Role,
						Role:       sc.Role,
						Model:      sc.Model,
						Status:     "running",
						Task:       sc.Task,
						IsSubagent: true,
						StartedAt:  time.Now(),
					})
					subMu.Lock()
					subagentTools[ev.StepIndex] = cid
					subMu.Unlock()
				}
			}
		case runner.KindToolEnd:
			wd.onToolEnd(ev.Tool)
			subMu.Lock()
			cid, hasChild := subagentTools[ev.StepIndex]
			if hasChild {
				delete(subagentTools, ev.StepIndex)
			}
			subMu.Unlock()
			if hasChild {
				ok := ev.Tool == nil || !ev.Tool.Failed
				var d time.Duration
				if ev.Tool != nil && ev.Tool.Duration > 0 {
					d = time.Duration(ev.Tool.Duration * float64(time.Second))
				}
				e.finishAgent(cid, ok, 0, d)
			}
		case runner.KindText:
			wd.onText(ev.Text)
		}
		if !a.quiet {
			e.emit(AgentEventMsg{Role: a.role, Ev: ev})
		}
	})
	// Finish any unclosed child subagents tracked from tool calls.
	subMu.Lock()
	for _, cid := range subagentTools {
		e.finishAgent(cid, err == nil, 0, 0)
	}
	subMu.Unlock()

	if logFile != nil {
		if cerr := logFile.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}
	tok := 0
	if res.Usage != nil {
		tok = res.Usage.TotalTokens
		e.update(func(s *Session) {
			s.TotalTokens += res.Usage.TotalTokens
			if res.Usage.InputTokens > 0 {
				s.LastInputTokens = res.Usage.InputTokens
			}
		})
		e.mu.Lock()
		e.tokens += res.Usage.TotalTokens
		if res.Usage.InputTokens > 0 {
			e.lastInputTokens = res.Usage.InputTokens
		}
		e.mu.Unlock()
	}
	usedModel := firstNonEmptyStr(res.Model, a.model)
	e.recordTelemetry(a.role, usedModel, res.Usage, res.Duration, cfg.Caveman)
	e.finishAgent(agentID, err == nil, tok, res.Duration)
	if !a.quiet {
		e.mu.Lock()
		e.activeRole = ""
		e.mu.Unlock()
		e.emit(AgentEndMsg{Role: a.role, OK: err == nil, Usage: res.Usage, Duration: res.Duration})
	}

	switch {
	case errors.Is(err, runner.ErrToSGuardrail):
		return res, err
	case authHit.Load():
		return res, fmt.Errorf("%w: %s (check official %s login/credentials; do not bypass auth or rotate keys)", ErrAuthFailed, shortDiag(res, err), provName)
	case policyHit.Load():
		return res, fmt.Errorf("%w: %s", ErrPolicyBlocked, shortDiag(res, err))
	case rateHit.Load():
		retryAfter := time.Duration(rateRetryNs.Load())
		if d, ok := ParseRetryAfter(res.Diagnostics()); ok && d > retryAfter {
			retryAfter = d
		}
		return res, &RateLimitError{RetryAfter: retryAfter, Detail: shortDiag(res, err)}
	case wd.tripped():
		return res, fmt.Errorf("%w (%s)", ErrToolLoop, wd.signature())
	case ctx.Err() != nil:
		return res, ctx.Err()
	case guardCtx.Err() == context.DeadlineExceeded:
		return res, fmt.Errorf("%s exceeded timeout %s", provName, timeout)
	case err != nil && IsAuthFailed(res, err):
		return res, fmt.Errorf("%w: %s (check official %s login/credentials; do not bypass auth or rotate keys)", ErrAuthFailed, shortDiag(res, err), provName)
	case err != nil && IsPolicyBlocked(res, err):
		return res, fmt.Errorf("%w: %s", ErrPolicyBlocked, shortDiag(res, err))
	case err != nil && IsRateLimited(res, err):
		retryAfter, _ := ParseRetryAfter(res.Diagnostics())
		return res, &RateLimitError{RetryAfter: retryAfter, Detail: shortDiag(res, err)}
	}
	return res, err
}

func shortDiag(res runner.Result, err error) string {
	s := strings.TrimSpace(res.Diagnostics())
	if s == "" && err != nil {
		s = strings.TrimSpace(err.Error())
	}
	if len(s) > 240 {
		s = s[len(s)-240:]
	}
	return s
}

const (
	watchdogConsecLimit         = 6
	watchdogTotalLimit          = 10
	watchdogFileReadConsecLimit = 12
	watchdogFileReadTotalLimit  = 30
	watchdogFileEditConsecLimit = 25
	watchdogFileEditTotalLimit  = 40
	watchdogFailedConsecLimit   = 4
)

type streamWatchdog struct {
	mu              sync.Mutex
	cancel          context.CancelFunc
	lastSig         string
	consecCount     int
	totalCounts     map[string]int
	lastFailSig     string
	failConsecCount int
	hit             atomic.Bool
	stuckSig        string
}

func toolWatchdogKey(tc *runner.ToolCall) string {
	if len(tc.Params) > 0 {
		if b, err := json.Marshal(tc.Params); err == nil {
			sum := sha256.Sum256(b)
			return tc.Name + "#" + hex.EncodeToString(sum[:8])
		}
	}
	return tc.Name + ":" + tc.Summary()
}

func hasAnyParam(params map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := params[k]; ok {
			return true
		}
	}
	return false
}

// watchdogLimits returns the consecutive and total call limits for a tool.
// agy's stream-json output omits detailed arguments (Target/Replacement/Content,
// StartLine/EndLine) for file tools and emits only {"Path": "..."}. Without
// relaxed thresholds for redacted file tools, legitimately reading a large file
// in chunks or applying multiple sequential edits to one file would look like
// identical repeated calls and trip the watchdog prematurely.
func watchdogLimits(tc *runner.ToolCall) (int, int) {
	switch strings.ToLower(strings.TrimSpace(tc.Name)) {
	case "edit_file", "write_file", "write_to_file", "replace_file_content",
		"multi_replace_file_content", "patch_file", "apply_patch",
		"str_replace", "str_replace_editor", "sed_file":
		if !hasAnyParam(tc.Params, "Target", "Replacement", "Content", "CodeContent",
			"ReplacementContent", "ReplacementChunks", "StartLine", "EndLine",
			"Patch", "Diff", "old_str", "new_str", "old_string", "new_string") {
			return watchdogFileEditConsecLimit, watchdogFileEditTotalLimit
		}
	case "read_file", "view_file", "view_file_outline", "view_code_item":
		if !hasAnyParam(tc.Params, "StartLine", "EndLine", "ByteOffset",
			"Offset", "Limit", "NodePaths", "start_line", "end_line", "offset", "limit") {
			return watchdogFileReadConsecLimit, watchdogFileReadTotalLimit
		}
	}
	return watchdogConsecLimit, watchdogTotalLimit
}

func (w *streamWatchdog) onTool(tc *runner.ToolCall) {
	if tc == nil {
		return
	}
	key := toolWatchdogKey(tc)
	displaySig := tc.Name + ":" + tc.Summary()
	consecLimit, totalLimit := watchdogLimits(tc)
	// Without parameters, toolWatchdogKey collapses all calls to the same tool
	// name (e.g. "exec:") into one key, so totalCounts cannot distinguish
	// distinct invocations across a turn. Keep consecLimit and failConsecLimit
	// active, but skip totalCounts for paramless calls.
	hasArgs := len(tc.Params) > 0 || tc.Summary() != ""
	w.mu.Lock()
	var totalHit bool
	if hasArgs {
		if w.totalCounts == nil {
			w.totalCounts = map[string]int{}
		}
		w.totalCounts[key]++
		totalHit = w.totalCounts[key] >= totalLimit
	}
	if key == w.lastSig {
		w.consecCount++
	} else {
		w.lastSig = key
		w.consecCount = 1
	}
	hit := w.consecCount >= consecLimit || totalHit
	if hit && w.stuckSig == "" {
		w.stuckSig = displaySig
	}
	w.mu.Unlock()
	if hit {
		w.hit.Store(true)
		w.cancel()
	}
}

func (w *streamWatchdog) onToolEnd(tc *runner.ToolCall) {
	if tc == nil {
		return
	}
	w.mu.Lock()
	if !tc.Failed {
		w.lastFailSig = ""
		w.failConsecCount = 0
		w.mu.Unlock()
		return
	}
	key := toolWatchdogKey(tc)
	if key == w.lastFailSig {
		w.failConsecCount++
	} else {
		w.lastFailSig = key
		w.failConsecCount = 1
	}
	hit := w.failConsecCount >= watchdogFailedConsecLimit
	if hit && w.stuckSig == "" {
		w.stuckSig = tc.Name + ":" + tc.Summary() + " (repeated failures)"
	}
	w.mu.Unlock()
	if hit {
		w.hit.Store(true)
		w.cancel()
	}
}

func (w *streamWatchdog) onText(txt string) {
	if strings.TrimSpace(txt) == "" {
		return
	}
	w.mu.Lock()
	w.consecCount = 0
	w.mu.Unlock()
}

func (w *streamWatchdog) tripped() bool { return w.hit.Load() }

func (w *streamWatchdog) signature() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stuckSig
}

func (e *Engine) warnOnce(key, format string, a ...any) {
	e.mu.Lock()
	seen := e.warned[key]
	e.warned[key] = true
	e.mu.Unlock()
	if !seen {
		e.info(LWarn, format, a...)
	}
}

// SetTelegramNotifier registers a synchronous notification callback used by
// the post-verification PR/MR workflow.
func (e *Engine) SetTelegramNotifier(fn func(context.Context, string) error) {
	e.mu.Lock()
	e.telegramNotify = fn
	e.mu.Unlock()
}

// SetPRWorkflowDeps overrides external CLI / sleep dependencies for testing the
// post-verification PR/MR workflow.
func (e *Engine) SetPRWorkflowDeps(deps *PRWorkflowDeps) {
	e.mu.Lock()
	e.prDeps = deps
	e.mu.Unlock()
}

func (e *Engine) notifyTelegram(ctx context.Context, text string) (bool, error) {
	e.mu.Lock()
	fn := e.telegramNotify
	e.mu.Unlock()
	if fn == nil {
		return false, nil
	}
	if err := fn(ctx, text); err != nil {
		e.info(LWarn, "Telegram notification warning (non-blocking): %v", err)
		return false, err
	}
	return true, nil
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	if id == "" {
		return "-"
	}
	return id
}

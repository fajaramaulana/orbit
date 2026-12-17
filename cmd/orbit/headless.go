package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/telegram"
)

const maxPipedStdinBytes = 512 * 1024

// Headless exit codes (deterministic for CI/CD automation).
const (
	ExitOK          = 0 // success / APPROVE
	ExitError       = 1 // error / interrupted
	ExitUnverified  = 2 // max_iter / unverified / not approved
	ExitRateLimited = 3 // rate-limited / paused
)

// HeadlessResult is the single JSON object printed to stdout when `--output json`
// is enabled in `orbit run`.
type HeadlessResult struct {
	Status       string                         `json:"status"`
	SessionID    string                         `json:"session_id"`
	Iterations   int                            `json:"iterations"`
	Tokens       int                            `json:"tokens"`
	FilesChanged []string                       `json:"files_changed"`
	VerifyPassed bool                           `json:"verify_passed"`
	Verdict      string                         `json:"verdict"`
	Summary      string                         `json:"summary"`
	Efficiency   *orchestrator.EfficiencyReport `json:"efficiency,omitempty"`
	Error        string                         `json:"error,omitempty"`
}

func runHeadless(args []string) int {
	return runHeadlessWithIO(args, os.Stdin, isTerminalFile(os.Stdin), os.Stdout, os.Stderr, nil)
}

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return true
	}
	fi, err := f.Stat()
	if err != nil {
		return true
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func readPipedStdin(r io.Reader, isTTY bool) (string, error) {
	if isTTY || r == nil {
		return "", nil
	}
	b, err := io.ReadAll(io.LimitReader(r, maxPipedStdinBytes))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// runHeadlessWithIO executes `orbit run` using injectable IO streams and an
// optional engine factory hook (used in unit tests).
func runHeadlessWithIO(
	args []string,
	stdin io.Reader,
	stdinIsTTY bool,
	stdout, stderr io.Writer,
	configureEngine func(*orchestrator.Engine),
) int {
	fs := flag.NewFlagSet("orbit run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		dirFlag        = fs.String("dir", "", "working directory (default: current directory)")
		providerFlag   = fs.String("provider", "", "agent CLI provider (agy|claude|codex|gemini; auto-detected when empty)")
		modeFlag       = fs.String("mode", "direct", "execution mode: direct | ask | loop")
		outputFlag     = fs.String("output", "text", "output format: text | json")
		modelHeavyFlag = fs.String("model-heavy", "", "override heavy model ID")
		modelFastFlag  = fs.String("model-fast", "", "override fast model ID")
		modelPlanFlag  = fs.String("model-plan", "", "override planner phase model ID")
		modelCoderFlag = fs.String("model-coder", "", "override coder (execute) phase model ID")
		heavyFlag      = fs.String("heavy", "", "alias for --model-heavy")
		fastFlag       = fs.String("fast", "", "alias for --model-fast")
		maxIterFlag    = fs.Int("max-iter", 0, "override MAX_ITER")
		maxTokensFlag  = fs.Int("max-tokens", 0, "override max session token budget (0 = unlimited)")
		cavemanFlag    = fs.String("caveman", "", "override caveman mode (off|lite|full|ultra)")
		effortFlag     = fs.String("effort", "", "override reasoning effort (low|medium|high|xhigh|max)")
		economyFlag    = fs.Bool("economy", false, "enable economy mode (fast model for interview/spec/ask/iter-1)")
		memoryFlag     = fs.String("memory", "", "override local session memory backend (off|local)")
		verifyFlag     = fs.String("verify", "", "custom verification command (or 'skip')")
		autoApprove    = fs.Bool("auto-approve", true, "auto-approve PLAN in headless loop mode")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Headless / Non-Interactive Runner\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit run [flags] [prompt]\n  cat context.txt | orbit run [flags] [prompt]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return ExitOK
		}
		return ExitError
	}
	maxTokensSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "max-tokens" {
			maxTokensSet = true
		}
	})

	outFormat := strings.ToLower(strings.TrimSpace(*outputFlag))
	if outFormat != "text" && outFormat != "json" {
		_, _ = fmt.Fprintf(stderr, "orbit run: invalid --output %q (use text|json)\n", *outputFlag)
		return ExitError
	}
	jsonMode := outFormat == "json"

	emitJSONError := func(msg string) int {
		_, _ = fmt.Fprintf(stderr, "orbit run: %s\n", msg)
		if jsonMode {
			writeHeadlessJSON(stdout, HeadlessResult{
				Status:       "error",
				FilesChanged: []string{},
				Summary:      msg,
				Error:        msg,
			})
		}
		return ExitError
	}

	if maxTokensSet && *maxTokensFlag < 0 {
		return emitJSONError(fmt.Sprintf("invalid --max-tokens %d (must be >= 0)", *maxTokensFlag))
	}

	piped, err := readPipedStdin(stdin, stdinIsTTY)
	if err != nil {
		return emitJSONError(fmt.Sprintf("failed to read stdin: %v", err))
	}

	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if piped != "" {
		if prompt == "" {
			prompt = piped
		} else {
			prompt = prompt + "\n\n# STDIN CONTEXT\n" + piped
		}
	}
	if prompt == "" {
		fs.Usage()
		if jsonMode {
			writeHeadlessJSON(stdout, HeadlessResult{
				Status:       "error",
				FilesChanged: []string{},
				Summary:      "empty prompt",
				Error:        "empty prompt",
			})
		}
		return ExitError
	}

	cwd := *dirFlag
	if cwd == "" {
		cwd, err = os.Getwd()
		if err != nil {
			return emitJSONError(err.Error())
		}
	}

	cfg := orchestrator.LoadConfig()
	if *providerFlag != "" {
		cfg.SetProviderOverride(*providerFlag)
	}
	if *modelHeavyFlag != "" {
		cfg.SetHeavyModel(*modelHeavyFlag)
	} else if *heavyFlag != "" {
		cfg.SetHeavyModel(*heavyFlag)
	}
	if *modelFastFlag != "" {
		cfg.SetFastModel(*modelFastFlag)
	} else if *fastFlag != "" {
		cfg.SetFastModel(*fastFlag)
	}
	if *modelPlanFlag != "" {
		cfg.SetPlannerModel(*modelPlanFlag)
	}
	if *modelCoderFlag != "" {
		cfg.SetCoderModel(*modelCoderFlag)
	}
	if *maxIterFlag > 0 {
		cfg.MaxIter = *maxIterFlag
	}
	if maxTokensSet {
		cfg.MaxSessionTokens = *maxTokensFlag
	}
	if *cavemanFlag != "" {
		norm, ok := orchestrator.NormalizeCaveman(*cavemanFlag)
		if !ok {
			return emitJSONError(fmt.Sprintf("invalid caveman level: %q", *cavemanFlag))
		}
		cfg.Caveman = norm
	}
	if *memoryFlag != "" {
		norm, ok := orchestrator.NormalizeMemoryBackend(*memoryFlag)
		if !ok {
			return emitJSONError(fmt.Sprintf("invalid memory backend: %q (use off|local)", *memoryFlag))
		}
		cfg.Memory.Backend = norm
	}
	if *effortFlag != "" {
		norm, ok := orchestrator.NormalizeEffort(*effortFlag)
		if !ok {
			return emitJSONError(fmt.Sprintf("invalid effort level: %q", *effortFlag))
		}
		cfg.Effort = norm
	}
	if *economyFlag {
		cfg.EconomyMode = true
	}

	mode, ok := orchestrator.ParseExecMode(*modeFlag)
	if !ok {
		return emitJSONError(fmt.Sprintf("invalid mode %q (use direct|ask|loop)", *modeFlag))
	}

	eng := orchestrator.New(cwd, cfg)
	defer eng.Shutdown()
	if cfg.Telegram.IsActive() {
		tgBridge := telegram.NewBridge(eng, cfg.Telegram, nil)
		tgBridge.Start(context.Background())
		defer tgBridge.Stop()
	}
	if configureEngine != nil {
		configureEngine(eng)
	}
	eng.SetExecMode(mode)

	sigCh := make(chan os.Signal, 1)
	doneCh := make(chan struct{})
	defer close(doneCh)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			_, _ = fmt.Fprintln(stderr, "\n[orbit] stopping process…")
			eng.Shutdown()
		case <-doneCh:
		}
	}()

	var startErr error
	if mode == orchestrator.ModeLoop {
		startErr = eng.StartGuidedGoal(orchestrator.GoalContract{
			Objective:   prompt,
			VerifyCmd:   strings.TrimSpace(*verifyFlag),
			ScopeMode:   orchestrator.GoalScopeStandard,
			AutoApprove: *autoApprove,
			Guided:      true,
		}, cfg.MaxIter, true)
	} else {
		startErr = eng.RunDirectPrompt(mode, prompt, "")
	}
	if startErr != nil {
		return emitJSONError(startErr.Error())
	}

	res, exitCode := streamHeadlessEvents(eng, mode, jsonMode, stdout, stderr)
	if jsonMode {
		writeHeadlessJSON(stdout, res)
	}
	return exitCode
}

func streamHeadlessEvents(
	eng *orchestrator.Engine,
	mode orchestrator.ExecMode,
	jsonMode bool,
	stdout, stderr io.Writer,
) (HeadlessResult, int) {
	textOut := stdout
	if jsonMode {
		textOut = stderr
	}

	var (
		hasErr      bool
		rateLimited bool
		gotAwait    bool
		lastErrText string
		lastText    bool
		lastResp    strings.Builder
		lastMD      string
	)

	flushLine := func() {
		if lastText {
			_, _ = fmt.Fprintln(textOut)
			lastText = false
		}
	}

	for msg := range eng.Events() {
		switch e := msg.(type) {
		case orchestrator.StatusMsg:
			if gotAwait && !e.Snap.Busy {
				flushLine()
				return buildHeadlessOutcome(eng, e.Snap, mode, hasErr, rateLimited, lastErrText, lastResp.String(), lastMD)
			}
		case orchestrator.PhaseMsg:
			flushLine()
			_, _ = fmt.Fprintf(stderr, "\n== %s ==\n", e.Title)
		case orchestrator.InfoMsg:
			flushLine()
			if e.Level == orchestrator.LError {
				hasErr = true
				lastErrText = e.Text
			}
			if orchestrator.LooksRateLimited(e.Text) {
				rateLimited = true
			}
			_, _ = fmt.Fprintln(stderr, e.Text)
		case orchestrator.AgentStartMsg:
			lastResp.Reset()
		case orchestrator.AgentEventMsg:
			switch e.Ev.Kind {
			case runner.KindText:
				_, _ = fmt.Fprint(textOut, e.Ev.Text)
				lastResp.WriteString(e.Ev.Text)
				lastText = true
			case runner.KindResult:
				if e.Ev.Response != "" && lastResp.Len() == 0 {
					lastResp.WriteString(e.Ev.Response)
				}
			case runner.KindToolStart:
				flushLine()
				_, _ = fmt.Fprintf(stderr, "  ▸ %s %s\n", e.Ev.Tool.Name, e.Ev.Tool.Summary())
			case runner.KindError:
				hasErr = true
				lastErrText = e.Ev.ErrorText
				if orchestrator.LooksRateLimited(e.Ev.ErrorText) {
					rateLimited = true
				}
				_, _ = fmt.Fprintf(stderr, "\n[error] %s\n", e.Ev.ErrorText)
			}
		case orchestrator.VerifyEndMsg:
			st := "PASS"
			if !e.Result.OK() {
				st = fmt.Sprintf("FAIL (exit %d)", e.Result.ExitCode)
			}
			_, _ = fmt.Fprintf(stderr, "  [verify] %s: %s\n", e.Result.Step.Name, st)
		case orchestrator.MarkdownMsg:
			flushLine()
			lastMD = e.Body
			_, _ = fmt.Fprintln(textOut, e.Body)
		case orchestrator.AwaitMsg:
			gotAwait = true
			if !eng.Busy() {
				flushLine()
				snap := eng.Snapshot()
				return buildHeadlessOutcome(eng, snap, mode, hasErr, rateLimited, lastErrText, lastResp.String(), lastMD)
			}
		}
	}
	snap := eng.Snapshot()
	return buildHeadlessOutcome(eng, snap, mode, hasErr, rateLimited, lastErrText, lastResp.String(), lastMD)
}

func buildHeadlessOutcome(
	eng *orchestrator.Engine,
	snap orchestrator.Snapshot,
	mode orchestrator.ExecMode,
	hasErr, rateLimited bool,
	lastErrText, respText, lastMD string,
) (HeadlessResult, int) {
	exitCode := determineHeadlessExitCode(snap, mode, hasErr, rateLimited)

	changed := eng.ChangedFiles()
	files := make([]string, 0, len(changed))
	for _, f := range changed {
		files = append(files, f.Path)
	}

	verifyPassed := snap.Verify == "PASS" || snap.Verify == "SKIP"
	if mode != orchestrator.ModeLoop && !hasErr && exitCode == ExitOK {
		verifyPassed = true
	}

	summary := strings.TrimSpace(respText)
	if summary == "" {
		summary = strings.TrimSpace(lastMD)
	}
	if summary == "" && snap.PauseReason != "" {
		summary = snap.PauseReason
	}
	if summary == "" && lastErrText != "" {
		summary = lastErrText
	}
	if len(summary) > 4000 {
		summary = runner.TruncateMiddle(summary, 4000)
	}

	status := snap.Status
	switch exitCode {
	case ExitOK:
		if status == "" || status == "idle" || status == orchestrator.StatusActive {
			status = orchestrator.StatusSuccess
		}
	case ExitRateLimited:
		if orchestrator.LooksRateLimited(snap.PauseReason) || rateLimited {
			status = "rate_limited"
		} else if status == "" || status == "idle" || status == orchestrator.StatusActive {
			status = orchestrator.StatusPaused
		}
	case ExitUnverified:
		if status == "" || status == "idle" || status == orchestrator.StatusActive {
			status = orchestrator.StatusMaxIter
		}
	case ExitError:
		if status == "" || status == "idle" || status == orchestrator.StatusActive || status == orchestrator.StatusSuccess {
			status = "error"
		}
	}

	rep := eng.SessionEfficiencyReport()
	res := HeadlessResult{
		Status:       status,
		SessionID:    snap.SessionID,
		Iterations:   snap.Iter,
		Tokens:       snap.Tokens,
		FilesChanged: files,
		VerifyPassed: verifyPassed,
		Verdict:      snap.Verdict,
		Summary:      summary,
		Efficiency:   &rep,
	}
	if exitCode != ExitOK && lastErrText != "" {
		res.Error = lastErrText
	} else if exitCode != ExitOK && snap.PauseReason != "" {
		res.Error = snap.PauseReason
	}
	return res, exitCode
}

// determineHeadlessExitCode maps final engine state to deterministic CI exit codes:
//   - 0: success / APPROVE
//   - 1: error / interrupted / cancelled
//   - 2: max_iter / unverified / not approved
//   - 3: rate-limited / paused
func determineHeadlessExitCode(snap orchestrator.Snapshot, mode orchestrator.ExecMode, hasErr, rateLimited bool) int {
	if rateLimited || snap.Status == orchestrator.StatusPaused || orchestrator.LooksRateLimited(snap.PauseReason) {
		return ExitRateLimited
	}
	if snap.Status == orchestrator.StatusMaxIter {
		return ExitUnverified
	}
	if snap.Status == orchestrator.StatusInterrupted || snap.Status == orchestrator.StatusCancelled {
		return ExitError
	}
	if mode == orchestrator.ModeLoop {
		if snap.Status == orchestrator.StatusSuccess && snap.Verdict == orchestrator.VerdictApprove {
			return ExitOK
		}
		if snap.Status == orchestrator.StatusAwaitApprov || snap.Verify == "FAIL" ||
			(snap.Verdict != "" && snap.Verdict != "-" && snap.Verdict != orchestrator.VerdictApprove) {
			return ExitUnverified
		}
		if hasErr {
			return ExitError
		}
		return ExitUnverified
	}
	if hasErr {
		return ExitError
	}
	return ExitOK
}

func writeHeadlessJSON(w io.Writer, res HeadlessResult) {
	if res.FilesChanged == nil {
		res.FilesChanged = []string{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
}

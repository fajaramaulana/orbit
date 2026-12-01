package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"orbit/internal/orchestrator"
	"orbit/internal/runner"
)

func runHeadless(args []string) int {
	fs := flag.NewFlagSet("orbit run", flag.ContinueOnError)
	var (
		dirFlag        = fs.String("dir", "", "working directory (default: current directory)")
		modeFlag       = fs.String("mode", "direct", "execution mode: direct | ask | loop")
		modelHeavyFlag = fs.String("model-heavy", "", "override heavy model ID")
		modelFastFlag  = fs.String("model-fast", "", "override fast model ID")
		heavyFlag      = fs.String("heavy", "", "alias for --model-heavy")
		fastFlag       = fs.String("fast", "", "alias for --model-fast")
		maxIterFlag    = fs.Int("max-iter", 0, "override MAX_ITER")
		cavemanFlag    = fs.String("caveman", "", "override caveman mode (off|lite|full|ultra)")
		effortFlag     = fs.String("effort", "", "override agy --effort (low|medium|high|xhigh|max)")
		verifyFlag     = fs.String("verify", "", "custom verification command (or 'skip')")
		autoApprove    = fs.Bool("auto-approve", true, "auto-approve PLAN in headless loop mode")
	)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "orbit v%s — Headless / Non-Interactive Runner\n\n", version)
		fmt.Fprintf(os.Stderr, "Pemakaian:\n  orbit run [flags] <prompt>\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		fs.Usage()
		return 2
	}

	cwd := *dirFlag
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "orbit run: %v\n", err)
			return 1
		}
	}

	cfg := orchestrator.LoadConfig()
	if *modelHeavyFlag != "" {
		cfg.HeavyModel = *modelHeavyFlag
	} else if *heavyFlag != "" {
		cfg.HeavyModel = *heavyFlag
	}
	if *modelFastFlag != "" {
		cfg.FastModel = *modelFastFlag
	} else if *fastFlag != "" {
		cfg.FastModel = *fastFlag
	}
	if *maxIterFlag > 0 {
		cfg.MaxIter = *maxIterFlag
	}
	if *cavemanFlag != "" {
		norm, ok := orchestrator.NormalizeCaveman(*cavemanFlag)
		if !ok {
			fmt.Fprintf(os.Stderr, "orbit run: caveman tidak valid: %q\n", *cavemanFlag)
			return 2
		}
		cfg.Caveman = norm
	}
	if *effortFlag != "" {
		norm, ok := orchestrator.NormalizeEffort(*effortFlag)
		if !ok {
			fmt.Fprintf(os.Stderr, "orbit run: effort tidak valid: %q\n", *effortFlag)
			return 2
		}
		cfg.Effort = norm
	}

	mode, ok := orchestrator.ParseExecMode(*modeFlag)
	if !ok {
		fmt.Fprintf(os.Stderr, "orbit run: mode tidak valid %q (gunakan direct|ask|loop)\n", *modeFlag)
		return 2
	}

	eng := orchestrator.New(cwd, cfg)
	defer eng.Shutdown()
	eng.SetExecMode(mode)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sigCh
		fmt.Fprintln(os.Stderr, "\n[orbit] menghentikan proses…")
		eng.Shutdown()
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
		fmt.Fprintf(os.Stderr, "orbit run: %v\n", startErr)
		return 1
	}

	return streamHeadlessEvents(eng)
}

func streamHeadlessEvents(eng *orchestrator.Engine) int {
	exitCode := 0
	var lastText bool
	for msg := range eng.Events() {
		switch e := msg.(type) {
		case orchestrator.PhaseMsg:
			if lastText {
				fmt.Println()
				lastText = false
			}
			fmt.Fprintf(os.Stderr, "\n== %s ==\n", e.Title)
		case orchestrator.InfoMsg:
			if lastText {
				fmt.Println()
				lastText = false
			}
			if e.Level == orchestrator.LError {
				exitCode = 1
			}
			fmt.Fprintln(os.Stderr, e.Text)
		case orchestrator.AgentEventMsg:
			switch e.Ev.Kind {
			case runner.KindText:
				fmt.Print(e.Ev.Text)
				lastText = true
			case runner.KindToolStart:
				if lastText {
					fmt.Println()
					lastText = false
				}
				fmt.Fprintf(os.Stderr, "  ▸ %s %s\n", e.Ev.Tool.Name, e.Ev.Tool.Summary())
			case runner.KindError:
				exitCode = 1
				fmt.Fprintf(os.Stderr, "\n[error] %s\n", e.Ev.ErrorText)
			}
		case orchestrator.VerifyEndMsg:
			st := "PASS"
			if !e.Result.OK() {
				st = fmt.Sprintf("FAIL (exit %d)", e.Result.ExitCode)
			}
			fmt.Fprintf(os.Stderr, "  [verify] %s: %s\n", e.Result.Step.Name, st)
		case orchestrator.MarkdownMsg:
			if lastText {
				fmt.Println()
				lastText = false
			}
			fmt.Println(e.Body)
		case orchestrator.AwaitMsg:
			if !eng.Busy() {
				if lastText {
					fmt.Println()
				}
				snap := eng.Snapshot()
				if snap.Status == orchestrator.StatusMaxIter || snap.Status == orchestrator.StatusPaused || snap.Status == orchestrator.StatusInterrupted {
					return 1
				}
				return exitCode
			}
		}
	}
	return exitCode
}

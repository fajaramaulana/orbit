package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/telegram"
	"github.com/fajaramaulana/orbit/internal/ui"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var version = "0.9.19"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run":
			os.Exit(runHeadless(os.Args[2:]))
		case "doctor":
			os.Exit(runDoctorCLI(os.Args[2:]))
		case "stats":
			os.Exit(runStatsCLI(os.Args[2:]))
		case "sessions":
			os.Exit(runSessionsCLI(os.Args[2:]))
		case "update":
			os.Exit(runUpdateCLI(os.Args[2:]))
		case "review":
			os.Exit(runReviewCLI(os.Args[2:]))
		case "commit":
			os.Exit(runCommitCLI(os.Args[2:]))
		}
	}
	var (
		dirFlag        = flag.String("dir", "", "working directory (default: current directory)")
		providerFlag   = flag.String("provider", "", "agent CLI provider (agy|claude|codex|gemini; auto-detected when empty)")
		modelHeavyFlag = flag.String("model-heavy", "", "override heavy model ID")
		modelFastFlag  = flag.String("model-fast", "", "override fast model ID")
		modelPlanFlag  = flag.String("model-plan", "", "override planner phase model ID")
		modelCoderFlag = flag.String("model-coder", "", "override coder (execute) phase model ID")
		heavyFlag      = flag.String("heavy", "", "alias for --model-heavy")
		fastFlag       = flag.String("fast", "", "alias for --model-fast")
		maxIterFlag    = flag.Int("max-iter", 0, "override MAX_ITER (default: 5)")
		resumeFlag     = flag.String("resume", "", "resume a specific session ID on startup")
		memoryFlag     = flag.String("memory", "", "local session memory backend (off|local)")
		noMouseFlag    = flag.Bool("no-mouse", false, "disable TUI mouse capture (use native terminal selection/copy)")
		showVersion    = flag.Bool("version", false, "print orbit version")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "orbit v%s — Interactive Agentic Coding TUI (pluggable official agent CLI)\n\n", version)
		fmt.Fprintf(os.Stderr, "Usage:\n"+
			"  orbit [flags] [initial task prompt]       interactive TUI\n"+
			"  orbit run [flags] [prompt]                headless / CI runner (--output json, stdin pipe)\n"+
			"  orbit doctor [--json] [-dir <path>]       environment & config diagnostics\n"+
			"  orbit stats [--json] [-dir <path>]        token & cost telemetry breakdown\n"+
			"  orbit sessions [--json] [filter query]    cross-repo saved sessions browser\n"+
			"  orbit review [--json] [-dir <path>] [staged|branch <base>|pr <num>|mr <num>]  AI code review\n"+
			"  orbit commit [--all|--agent-only] [-m <msg>] [--yes] [--json] [-dir <path>] [paths...]  selective AI commit\n"+
			"  orbit update [--check] [--force] [--version <tag>] [--json]  check/install latest orbit release\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *showVersion {
		fmt.Printf("orbit v%s\n", version)
		return
	}

	cwd := *dirFlag
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "orbit: failed to read working directory: %v\n", err)
			os.Exit(1)
		}
	}

	cfg := orchestrator.LoadConfig()
	if *providerFlag != "" {
		cfg.SetProviderOverride(*providerFlag)
	}
	if prov, bin, perr := runner.ResolveProvider(cfg.Provider, cfg.EffectiveBinary()); perr == nil && prov != nil && prov.Capabilities().SelfUpdate {
		if out, err := prov.UpdateCLI(context.Background(), bin); err != nil {
			fmt.Fprintf(os.Stderr, "orbit: %s update skipped/failed: %v\n", prov.Name(), err)
		} else if out != "" {
			fmt.Fprintf(os.Stderr, "orbit: %s\n", out)
		}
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
	if *memoryFlag != "" {
		norm, ok := orchestrator.NormalizeMemoryBackend(*memoryFlag)
		if !ok {
			fmt.Fprintf(os.Stderr, "orbit: invalid --memory %q (expected off or local)\n", *memoryFlag)
			os.Exit(1)
		}
		cfg.Memory.Backend = norm
	}
	if *noMouseFlag {
		cfg.MouseCapture = false
	}

	eng := orchestrator.New(cwd, cfg)
	defer eng.Shutdown()

	var tgBridge *telegram.Bridge
	if cfg.Telegram.IsActive() {
		tgBridge = telegram.NewBridge(eng, cfg.Telegram, nil)
		tgBridge.Start(context.Background())
		defer tgBridge.Stop()
	}

	mdStyle := "dark"
	if !lipgloss.HasDarkBackground() {
		mdStyle = "light"
	}

	initialPrompt := strings.TrimSpace(strings.Join(flag.Args(), " "))

	m := ui.New(eng, version, mdStyle)
	if tgBridge != nil {
		m.SetTelegramBridge(tgBridge)
	}
	if *resumeFlag == "" && initialPrompt == "" {
		m.EnableSplash()
	}
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if cfg.MouseCapture {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	p := tea.NewProgram(m, opts...)

	// Tangkap SIGHUP/SIGTERM agar subprocess process-group `agy` & terminal bersih.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGHUP, syscall.SIGTERM)
	go func() {
		<-sigCh
		eng.Shutdown()
		p.Quit()
	}()

	if *resumeFlag != "" {
		if err := eng.Resume(*resumeFlag); err != nil {
			fmt.Fprintf(os.Stderr, "orbit: %v\n", err)
			os.Exit(1)
		}
	} else if initialPrompt != "" {
		if err := eng.StartTask(initialPrompt); err != nil {
			fmt.Fprintf(os.Stderr, "orbit: %v\n", err)
			os.Exit(1)
		}
	}

	if _, err := p.Run(); err != nil {
		eng.Shutdown()
		fmt.Fprintf(os.Stderr, "orbit error: %v\n", err)
		os.Exit(1)
	}
}

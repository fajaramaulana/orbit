package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"orbit/internal/orchestrator"
	"orbit/internal/ui"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var version = "0.6.0"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(runHeadless(os.Args[2:]))
	}
	var (
		dirFlag        = flag.String("dir", "", "working directory (default: current directory)")
		modelHeavyFlag = flag.String("model-heavy", "", "override heavy model ID")
		modelFastFlag  = flag.String("model-fast", "", "override fast model ID")
		heavyFlag      = flag.String("heavy", "", "alias for --model-heavy")
		fastFlag       = flag.String("fast", "", "alias for --model-fast")
		maxIterFlag    = flag.Int("max-iter", 0, "override MAX_ITER (default: 5)")
		resumeFlag     = flag.String("resume", "", "langsung lanjutkan session ID tertentu saat TUI terbuka")
		showVersion    = flag.Bool("version", false, "tampilkan versi orbit")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "orbit v%s — Interactive Agentic Coding TUI (wrapping official `agy` CLI)\n\n", version)
		fmt.Fprintf(os.Stderr, "Pemakaian:\n  orbit [flags] [initial task prompt]\n  orbit run [flags] <prompt>   (mode headless / non-interaktif)\n\nFlags:\n")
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
			fmt.Fprintf(os.Stderr, "orbit: gagal membaca direktori kerja: %v\n", err)
			os.Exit(1)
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

	eng := orchestrator.New(cwd, cfg)
	defer eng.Shutdown()

	mdStyle := "dark"
	if !lipgloss.HasDarkBackground() {
		mdStyle = "light"
	}

	m := ui.New(eng, version, mdStyle)
	p := tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)

	// Tangkap SIGHUP/SIGTERM agar subprocess process-group `agy` & terminal bersih.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGHUP, syscall.SIGTERM)
	go func() {
		<-sigCh
		eng.Shutdown()
		p.Quit()
	}()

	initialPrompt := strings.TrimSpace(strings.Join(flag.Args(), " "))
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

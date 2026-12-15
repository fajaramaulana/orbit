package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

func runDoctorCLI(args []string) int {
	return runDoctorWithIO(args, os.Stdout, os.Stderr, nil)
}

func runDoctorWithIO(args []string, stdout, stderr io.Writer, deps *orchestrator.DoctorDeps) int {
	fs := flag.NewFlagSet("orbit doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		jsonFlag     = fs.Bool("json", false, "output diagnostic report as JSON")
		dirFlag      = fs.String("dir", "", "working directory to inspect (default: current directory)")
		providerFlag = fs.String("provider", "", "agent CLI provider to inspect (agy|claude|codex|gemini)")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Environment & Configuration Diagnostics\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit doctor [--json] [-dir <path>]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}

	cwd := *dirFlag
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "orbit doctor: %v\n", err)
			return 1
		}
	}

	if *providerFlag != "" {
		var merged orchestrator.DoctorDeps
		if deps != nil {
			merged = *deps
		}
		merged.ProviderOverride = *providerFlag
		deps = &merged
	}
	rep := orchestrator.RunDoctor(context.Background(), cwd, deps)
	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		_, _ = fmt.Fprintf(stdout, "orbit v%s doctor\n\n", version)
		for _, c := range rep.Checks {
			_, _ = fmt.Fprintf(stdout, "  [%-4s] %-16s %s\n", c.Status, c.Name, c.Detail)
		}
		_, _ = fmt.Fprintf(stdout, "\nSummary: %d passed, %d warnings, %d failed\n", rep.Passed, rep.Warned, rep.Failed)
	}
	if rep.Failed > 0 {
		return 1
	}
	return 0
}

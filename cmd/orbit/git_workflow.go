package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

func runReviewCLI(args []string) int {
	return runReviewWithIO(args, os.Stdout, os.Stderr, nil)
}

func runReviewWithIO(args []string, stdout, stderr io.Writer, deps *orchestrator.GitWorkflowDeps) int {
	fs := flag.NewFlagSet("orbit review", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		jsonFlag     = fs.Bool("json", false, "output ReviewReport as JSON")
		dirFlag      = fs.String("dir", "", "repository directory (default: current directory)")
		providerFlag = fs.String("provider", "", "agent CLI provider (agy|claude|codex|gemini)")
		stagedFlag   = fs.Bool("staged", false, "review staged changes")
		branchFlag   = fs.String("branch", "", "review branch diff against base")
		prFlag       = fs.String("pr", "", "review GitHub PR number via gh")
		mrFlag       = fs.String("mr", "", "review GitLab MR number via glab")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Git-aware AI Code Review\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit review [--json] [-dir <path>] [staged|branch <base>|pr <num>|mr <num>]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}

	flagModes := 0
	if *stagedFlag {
		flagModes++
	}
	if *branchFlag != "" {
		flagModes++
	}
	if *prFlag != "" {
		flagModes++
	}
	if *mrFlag != "" {
		flagModes++
	}
	if flagModes > 1 {
		_, _ = fmt.Fprintln(stderr, "orbit review: specify at most one of --staged, --branch, --pr, --mr")
		return 1
	}
	if flagModes > 0 && len(fs.Args()) > 0 {
		_, _ = fmt.Fprintf(stderr, "orbit review: unexpected positional arguments with target flag: %s\n", strings.Join(fs.Args(), " "))
		return 1
	}

	var target orchestrator.ReviewTarget
	var err error
	switch {
	case *stagedFlag:
		target = orchestrator.ReviewTarget{Kind: orchestrator.ReviewStaged}
	case *branchFlag != "":
		target, err = orchestrator.ParseReviewArgs([]string{"branch", *branchFlag})
	case *prFlag != "":
		target, err = orchestrator.ParseReviewArgs([]string{"pr", *prFlag})
	case *mrFlag != "":
		target, err = orchestrator.ParseReviewArgs([]string{"mr", *mrFlag})
	default:
		target, err = orchestrator.ParseReviewArgs(fs.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "orbit review: %v\n", err)
		return 1
	}

	cwd := resolveCLIWorkDir(*dirFlag)
	cfg := orchestrator.LoadConfig()
	if *providerFlag != "" {
		cfg.SetProviderOverride(*providerFlag)
	}
	eng := orchestrator.New(cwd, cfg)
	defer eng.Shutdown()

	rep, err := eng.RunReview(context.Background(), target, deps, true)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "orbit review: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}
	_, _ = fmt.Fprintln(stdout, orchestrator.FormatReviewReportMarkdown(rep))
	return 0
}

func runCommitCLI(args []string) int {
	return runCommitWithIO(args, os.Stdin, os.Stdout, os.Stderr)
}

func runCommitWithIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("orbit commit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		allFlag       = fs.Bool("all", false, "include all changed files (excluding protected_paths)")
		agentOnlyFlag = fs.Bool("agent-only", false, "require session snapshot and commit only agent-touched files")
		msgFlag       = fs.String("m", "", "commit message (skips AI generation)")
		yesFlag       = fs.Bool("yes", false, "skip confirmation prompt")
		jsonFlag      = fs.Bool("json", false, "output CommitResult as JSON")
		dirFlag       = fs.String("dir", "", "repository directory (default: current directory)")
		providerFlag  = fs.String("provider", "", "agent CLI provider (agy|claude|codex|gemini)")
		sessionFlag   = fs.String("session", "", "specific session ID for snapshot lookup")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Selective AI Commit\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit commit [--all|--agent-only] [-m <msg>] [--yes] [--json] [-dir <path>] [-session <id>] [paths...]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}

	opts := orchestrator.CommitOptions{
		All:       *allFlag,
		AgentOnly: *agentOnlyFlag,
		Message:   *msgFlag,
		Paths:     fs.Args(),
		SessionID: *sessionFlag,
	}
	if opts.All && opts.AgentOnly {
		_, _ = fmt.Fprintln(stderr, "orbit commit: cannot combine --all and --agent-only")
		return 1
	}
	if (opts.All || opts.AgentOnly) && len(opts.Paths) > 0 {
		_, _ = fmt.Fprintln(stderr, "orbit commit: cannot combine --all or --agent-only with explicit file paths")
		return 1
	}

	cwd := resolveCLIWorkDir(*dirFlag)
	cfg := orchestrator.LoadConfig()
	if *providerFlag != "" {
		cfg.SetProviderOverride(*providerFlag)
	}
	eng := orchestrator.New(cwd, cfg)
	defer eng.Shutdown()

	plan, err := eng.PrepareCommit(context.Background(), opts, true)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "orbit commit: %v\n", err)
		return 1
	}

	if !*yesFlag {
		if *jsonFlag || !isReaderTTY(stdin) {
			_, _ = fmt.Fprintf(stderr, "orbit commit: confirmation required (pass --yes to commit %d file(s))\n", len(plan.Files))
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "Files (%s):\n", plan.Source)
		for _, f := range plan.Files {
			_, _ = fmt.Fprintf(stdout, "  + %s\n", f)
		}
		if len(plan.ExcludedProtected) > 0 {
			_, _ = fmt.Fprintf(stdout, "Excluded protected: %s\n", strings.Join(plan.ExcludedProtected, ", "))
		}
		_, _ = fmt.Fprintf(stdout, "\nMessage:\n%s\n\nCommit these files? [y/N]: ", plan.Message)
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			_, _ = fmt.Fprintln(stdout, "Aborted.")
			return 1
		}
	}

	res, err := eng.ExecuteCommit(plan)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "orbit commit: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}
	first := strings.Split(strings.TrimSpace(res.Message), "\n")[0]
	_, _ = fmt.Fprintf(stdout, "Committed %s (%d file(s)): %s\n", res.Hash, len(res.Files), first)
	return 0
}

func resolveCLIWorkDir(dirFlag string) string {
	cwd := dirFlag
	if cwd == "" {
		if d, err := os.Getwd(); err == nil {
			cwd = d
		}
	}
	if cwd != "" {
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
	}
	return cwd
}

func isReaderTTY(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return false
	}
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return (st.Mode() & os.ModeCharDevice) != 0
}

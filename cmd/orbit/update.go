package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/fajaramaulana/orbit/internal/updater"
)

func runUpdateCLI(args []string) int {
	return runUpdateWithIO(args, os.Stdout, os.Stderr, nil)
}

func runUpdateWithIO(args []string, stdout, stderr io.Writer, deps *updater.Deps) int {
	fs := flag.NewFlagSet("orbit update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		checkFlag = fs.Bool("check", false, "check for a newer release without installing")
		forceFlag = fs.Bool("force", false, "reinstall even if already on the target version")
		targetVer = fs.String("version", "", "install a specific release tag/version (e.g. v0.9.0)")
		jsonFlag  = fs.Bool("json", false, "output result as JSON")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Self-Updater (GitHub Releases)\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit update [--check] [--force] [--version <tag>] [--json]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "orbit update: unexpected arguments: %v\n", fs.Args())
		fs.Usage()
		return 1
	}

	if *checkFlag {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		chk, err := updater.CheckLatest(ctx, version, deps)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "orbit update: %v\n", err)
			return 1
		}
		if *jsonFlag {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(chk)
			return 0
		}
		if chk.UpdateAvailable {
			_, _ = fmt.Fprintf(stdout, "orbit v%s -> %s available (run 'orbit update' to install)\n", chk.CurrentVersion, chk.LatestTag)
		} else {
			_, _ = fmt.Fprintf(stdout, "orbit v%s is up to date (latest %s)\n", chk.CurrentVersion, chk.LatestTag)
		}
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := updater.SelfUpdate(ctx, version, *targetVer, *forceFlag, deps)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "orbit update: %v\n", err)
		return 1
	}
	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}
	if res.AlreadyLatest {
		_, _ = fmt.Fprintf(stdout, "orbit v%s is already up to date (latest %s)\n", res.PreviousVersion, res.NewTag)
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "Updated orbit v%s -> %s (%s)\n", res.PreviousVersion, res.NewTag, res.BinaryPath)
	return 0
}

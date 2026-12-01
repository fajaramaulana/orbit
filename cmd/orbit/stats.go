package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"orbit/internal/orchestrator"
)

type statsJSONPayload struct {
	SessionID string                         `json:"session_id,omitempty"`
	Session   *orchestrator.SessionTelemetry `json:"session,omitempty"`
	Global    orchestrator.GlobalStats       `json:"global"`
}

func runStatsCLI(args []string) int {
	return runStatsWithIO(args, os.Stdout, os.Stderr)
}

func runStatsWithIO(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("orbit stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		jsonFlag    = fs.Bool("json", false, "output telemetry as JSON")
		dirFlag     = fs.String("dir", "", "repository directory for session lookup (default: current directory)")
		sessionFlag = fs.String("session", "", "specific session ID to inspect")
	)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Token & Cost Telemetry\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit stats [--json] [-dir <path>] [-session <id>]\n\nFlags:\n")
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
		if d, err := os.Getwd(); err == nil {
			cwd = d
		}
	}
	if cwd != "" {
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
	}

	global := orchestrator.LoadGlobalStats()
	var sessTele orchestrator.SessionTelemetry
	var sessID string
	var hasSess bool

	if cwd != "" {
		repo := orchestrator.DetectRepo(cwd)
		if *sessionFlag != "" {
			s, err := orchestrator.LoadSession(repo, *sessionFlag)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "orbit stats: %v\n", err)
				return 1
			}
			sessID = s.ID
			if s.Telemetry != nil {
				sessTele = s.Telemetry.Clone()
				hasSess = true
			}
		} else if list := orchestrator.ListSessions(repo, false); len(list) > 0 {
			latest := list[0]
			sessID = latest.ID
			if latest.Telemetry != nil {
				sessTele = latest.Telemetry.Clone()
				hasSess = true
			}
		}
	}

	if *jsonFlag {
		payload := statsJSONPayload{
			SessionID: sessID,
			Global:    global,
		}
		if hasSess {
			cp := sessTele.Clone()
			payload.Session = &cp
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(payload)
		return 0
	}

	_, _ = fmt.Fprintln(stdout, orchestrator.FormatStatsMarkdown(sessTele, global, sessID))
	return 0
}

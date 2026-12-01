package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

type sessionsJSONPayload struct {
	Count    int                             `json:"count"`
	Query    string                          `json:"query,omitempty"`
	Sessions []orchestrator.CrossRepoSession `json:"sessions"`
}

func runSessionsCLI(args []string) int {
	return runSessionsWithIO(args, os.Stdout, os.Stderr)
}

func runSessionsWithIO(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("orbit sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonFlag := fs.Bool("json", false, "output sessions list as JSON")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "orbit v%s — Cross-Repo Session Browser\n\n", version)
		_, _ = fmt.Fprintf(stderr, "Usage:\n  orbit sessions [--json] [filter query]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	sessions := orchestrator.ListAllSessions(query)
	if sessions == nil {
		sessions = []orchestrator.CrossRepoSession{}
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(sessionsJSONPayload{
			Count:    len(sessions),
			Query:    query,
			Sessions: sessions,
		})
		return 0
	}

	if len(sessions) == 0 {
		if query != "" {
			_, _ = fmt.Fprintf(stdout, "No sessions matching %q.\n", query)
		} else {
			_, _ = fmt.Fprintln(stdout, "No saved orbit sessions found.")
		}
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "Found %d session(s):\n\n", len(sessions))
	for _, s := range sessions {
		updated := "-"
		if !s.UpdatedAt.IsZero() {
			updated = s.UpdatedAt.Local().Format("2006-01-02 15:04")
		}
		_, _ = fmt.Fprintf(stdout, "  %s  [%s · %s]  updated %s\n", s.SessionID, s.Status, s.Phase, updated)
		_, _ = fmt.Fprintf(stdout, "    Repo:   %s\n", s.RepoPath)
		_, _ = fmt.Fprintf(stdout, "    Goal:   %s\n", s.Goal)
		_, _ = fmt.Fprintf(stdout, "    Resume: %s\n\n", s.ResumeCommand)
	}
	return 0
}

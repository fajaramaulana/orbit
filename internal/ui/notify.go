package ui

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

// FormatTerminalTitle formats the dynamic OSC 0/2 terminal title according to
// the current engine state for `herdr` / `tmux` pane visibility.
func FormatTerminalTitle(snap orchestrator.Snapshot, repo orchestrator.RepoInfo) string {
	repoLabel := repo.Name
	if repoLabel == "" {
		repoLabel = "orbit"
	}
	state := orchestrator.RuntimeState(snap)
	switch state {
	case "working":
		detail := string(snap.Phase)
		if snap.Phase == orchestrator.PhaseIdle && snap.Job != "" {
			detail = strings.ToUpper(snap.Job)
		}
		return fmt.Sprintf("orbit [WORKING] %s (%s)", repoLabel, detail)
	case "waiting":
		reason := "input"
		switch snap.Await {
		case orchestrator.AwaitDiscovery:
			reason = "discovery"
		case orchestrator.AwaitApproval:
			reason = "approval"
		}
		if strings.Contains(strings.ToLower(snap.PauseReason), "watchdog") {
			reason = "stuck"
		}
		return fmt.Sprintf("orbit [WAITING] %s (%s)", repoLabel, reason)
	case "paused":
		reason := "paused"
		low := strings.ToLower(snap.PauseReason)
		switch {
		case strings.Contains(low, "rate limit") || strings.Contains(low, "kuota"):
			reason = "rate-limit"
		case strings.Contains(low, "watchdog"):
			reason = "stuck"
		case strings.Contains(low, "ctrl+c") || strings.Contains(low, "user"):
			reason = "interrupted"
		}
		return fmt.Sprintf("orbit [PAUSED] %s (%s)", repoLabel, reason)
	case "done":
		return fmt.Sprintf("orbit [DONE] %s", repoLabel)
	case "error":
		return fmt.Sprintf("orbit [ERROR] %s", repoLabel)
	default:
		return fmt.Sprintf("orbit [IDLE] %s", repoLabel)
	}
}

// WrapTmuxDCS wraps an escape sequence in a tmux DCS passthrough when inside tmux.
func WrapTmuxDCS(seq string, inTmux bool) string {
	if !inTmux {
		return seq
	}
	escaped := strings.ReplaceAll(seq, "\x1b", "\x1b\x1b")
	return "\x1bPtmux;" + escaped + "\x1b\\"
}

// BuildOSC9 returns an OSC 9 notification escape sequence (optionally wrapped
// for tmux passthrough) along with terminal BEL.
func BuildOSC9(msg string, inTmux bool) string {
	clean := strings.NewReplacer("\x1b", "", "\x07", "", "\r", " ", "\n", " ").Replace(msg)
	osc := fmt.Sprintf("\x1b]9;%s\x07", clean)
	return "\a" + WrapTmuxDCS(osc, inTmux)
}

// BuildOSC0Title returns an OSC 0/2 title sequence.
func BuildOSC0Title(title string) string {
	clean := strings.NewReplacer("\x1b", "", "\x07", "", "\r", " ", "\n", " ").Replace(title)
	return fmt.Sprintf("\x1b]0;%s\x07", clean)
}

func emitTerminalSeq(w io.Writer, seq string) {
	if w == nil || seq == "" {
		return
	}
	_, _ = io.WriteString(w, seq)
}

func (m *Model) notifyTransition(prevState, nextState string, snap orchestrator.Snapshot) {
	if prevState != "working" || nextState == "working" || nextState == "idle" {
		return
	}
	var summary string
	switch nextState {
	case "waiting":
		reason := "waiting for input"
		switch snap.Await {
		case orchestrator.AwaitApproval:
			reason = "waiting for PLAN approval"
		case orchestrator.AwaitDiscovery:
			reason = "waiting for Discovery answers"
		}
		summary = fmt.Sprintf("orbit [%s]: %s", m.repo.Name, reason)
	case "done":
		summary = fmt.Sprintf("orbit [%s]: done ✓", m.repo.Name)
	case "paused":
		summary = fmt.Sprintf("orbit [%s]: paused (%s)", m.repo.Name, snap.PauseReason)
	case "error":
		summary = fmt.Sprintf("orbit [%s]: stopped with error", m.repo.Name)
	default:
		return
	}
	inTmux := os.Getenv("TMUX") != ""
	emitTerminalSeq(m.termOut, BuildOSC9(summary, inTmux))
	if m.eng.Config().Notifications {
		sendDesktopNotification("orbit", summary)
	}
}

func sendDesktopNotification(title, body string) {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return
	}
	cmd := exec.Command(bin, title, body)
	cmd.Stdin = nil
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

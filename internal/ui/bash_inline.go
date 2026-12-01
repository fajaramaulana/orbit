package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

type bashInlineResultMsg struct {
	cmd      string
	output   string
	exitCode int
	dur      time.Duration
	attach   bool
	err      error
}

// ParseInlineBash checks for `!command` (attach=true) or `!!command` (attach=false).
func ParseInlineBash(input string) (cmd string, attach bool, ok bool) {
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "!") {
		return "", false, false
	}
	if strings.HasPrefix(trimmed, "!!") {
		c := strings.TrimSpace(trimmed[2:])
		return c, false, c != ""
	}
	c := strings.TrimSpace(trimmed[1:])
	return c, true, c != ""
}

func runInlineBashCmd(dir, shellCmd string, attach bool) tea.Cmd {
	return func() tea.Msg {
		start := time.Now()
		out, code, err := execShellSnippet(context.Background(), dir, shellCmd, 60*time.Second)
		return bashInlineResultMsg{
			cmd:      shellCmd,
			output:   out,
			exitCode: code,
			dur:      time.Since(start),
			attach:   attach,
			err:      err,
		}
	}
}

func execShellSnippet(parent context.Context, dir, shellCmd string, timeout time.Duration) (string, int, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", shellCmd)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "CI=true", "NO_COLOR=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	out, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return string(out), code, err
}

func (m *Model) handleBashInlineResult(msg bashInlineResultMsg) {
	st := stOK
	if msg.exitCode != 0 {
		st = stFail
	}
	outText := strings.TrimRight(msg.output, "\r\n")
	if outText == "" && msg.err != nil {
		outText = msg.err.Error()
	}
	label := "! " + msg.cmd
	if !msg.attach {
		label = "!! " + msg.cmd
	}
	m.add(&block{
		kind:    bkTool,
		name:    "shell",
		summary: label,
		output:  outText,
		state:   st,
		dur:     msg.dur.Seconds(),
		final:   true,
	})
	if msg.attach {
		m.eng.AddBashContext(msg.cmd, fmt.Sprintf("[exit %d]\n%s", msg.exitCode, outText))
		m.addInfo(orchestrator.LDim, fmt.Sprintf("📎 Output of `!%s` (exit %d) attached to next prompt.", msg.cmd, msg.exitCode))
	} else {
		m.addInfo(orchestrator.LDim, fmt.Sprintf("💻 `!!%s` finished (exit %d, local only).", msg.cmd, msg.exitCode))
	}
	m.refreshStream(true)
}

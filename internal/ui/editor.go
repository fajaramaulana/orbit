package ui

import (
	"os"
	"os/exec"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

type editorFinishedMsg struct {
	target   string // "prompt" | "plan"
	tempPath string
	err      error
}

func resolveEditor() string {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	for _, bin := range []string{"nano", "vi"} {
		if _, err := exec.LookPath(bin); err == nil {
			return bin
		}
	}
	return "vi"
}

func (m *Model) openExternalEditor() tea.Cmd {
	editor := resolveEditor()
	if m.tab == tabPlan || m.mode == modeApproval {
		if planPath := m.eng.ActivePlanPath(); planPath != "" {
			cmd := exec.Command("sh", "-c", editor+` "$1"`, "_", planPath)
			return tea.ExecProcess(cmd, func(err error) tea.Msg {
				return editorFinishedMsg{target: "plan", err: err}
			})
		}
	}
	f, err := os.CreateTemp("", "orbit-prompt-*.md")
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ Failed to create temporary editor file: "+err.Error())
		return nil
	}
	tmpPath := f.Name()
	if _, werr := f.WriteString(m.ta.Value()); werr != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		m.addInfo(orchestrator.LError, "✗ Failed to write temp file: "+werr.Error())
		return nil
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(tmpPath)
		m.addInfo(orchestrator.LError, "✗ Failed to close temp file: "+cerr.Error())
		return nil
	}
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "_", tmpPath)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editorFinishedMsg{target: "prompt", tempPath: tmpPath, err: err}
	})
}

func (m *Model) openGoalEditor() tea.Cmd {
	goalPath := m.eng.ActiveGoalPath()
	if goalPath == "" {
		m.addInfo(orchestrator.LWarn, "No active GOAL.md file yet. Run `/guided-goal` first.")
		return nil
	}
	editor := resolveEditor()
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "_", goalPath)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editorFinishedMsg{target: "goal", err: err}
	})
}

func (m *Model) openRulesEditor() tea.Cmd {
	rulesPath := orchestrator.RepoRulesPath(m.repo)
	if _, err := os.Stat(rulesPath); os.IsNotExist(err) {
		_ = orchestrator.AddRepoRule(m.repo, "Add repository rules here")
	}
	editor := resolveEditor()
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "_", rulesPath)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editorFinishedMsg{target: "rules", err: err}
	})
}

func (m *Model) handleEditorFinished(msg editorFinishedMsg) {
	if msg.tempPath != "" {
		defer func() { _ = os.Remove(msg.tempPath) }()
	}
	if msg.err != nil {
		m.addInfo(orchestrator.LError, "✗ Editor exited with error: "+msg.err.Error())
		return
	}
	switch msg.target {
	case "plan":
		if m.eng.ReloadPlanFromDisk() {
			m.addInfo(orchestrator.LSuccess, "✓ PLAN.md reloaded from editor.")
		}
		return
	case "goal":
		if m.eng.ReloadGoalFromDisk() {
			m.addInfo(orchestrator.LSuccess, "✓ GOAL.md reloaded from editor.")
		}
		return
	case "rules":
		m.addInfo(orchestrator.LSuccess, "✓ Repository rules (`/remember`) saved.")
		return
	}
	if msg.tempPath != "" {
		b, err := os.ReadFile(msg.tempPath)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ Failed to read editor output: "+err.Error())
			return
		}
		m.ta.SetValue(strings.TrimRight(string(b), "\r\n"))
		m.ta.CursorEnd()
		m.updateAtPopup()
	}
}

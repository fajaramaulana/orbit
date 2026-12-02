package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/updater"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *Model) checkUpdateCmd(manual bool) tea.Cmd {
	ver := m.version
	deps := m.updateDeps
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := updater.CheckLatest(ctx, ver, deps)
		return updateCheckMsg{res: res, err: err, manual: manual}
	}
}

func (m *Model) applyUpdateCmd(targetTag string) tea.Cmd {
	ver := m.version
	deps := m.updateDeps
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		res, err := updater.SelfUpdate(ctx, ver, targetTag, false, deps)
		return updateApplyMsg{res: res, err: err}
	}
}

func (m *Model) cmdUpdate(rest string) tea.Cmd {
	arg := strings.TrimSpace(rest)
	if strings.EqualFold(arg, "check") || arg == "--check" {
		m.addInfo(orchestrator.LDim, "⏳ Checking for orbit updates…")
		return m.checkUpdateCmd(true)
	}
	if m.updateApplying {
		m.addInfo(orchestrator.LWarn, "Update already in progress…")
		return nil
	}
	m.updateApplying = true
	m.addInfo(orchestrator.LDim, "⏳ Downloading & verifying orbit update…")
	return m.applyUpdateCmd(arg)
}

func (m *Model) handleUpdateCheck(msg updateCheckMsg) tea.Cmd {
	if msg.err != nil {
		if msg.manual {
			m.addInfo(orchestrator.LWarn, "⚠ Update check failed: "+msg.err.Error())
		}
		return nil
	}
	if msg.res.UpdateAvailable {
		m.updateAvailable = msg.res.LatestTag
		if msg.manual {
			m.setToastFor(fmt.Sprintf("⬆ orbit %s available — run /update or `orbit update`", msg.res.LatestTag), 6*time.Second)
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("⬆ New version %s available (current v%s). Run /update to install.", msg.res.LatestTag, msg.res.CurrentVersion))
			return nil
		}
		if !m.updateApplying {
			m.updateApplying = true
			m.setToastFor(fmt.Sprintf("⬆ Auto-updating orbit to %s…", msg.res.LatestTag), 6*time.Second)
			m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ Auto-updating orbit v%s -> %s…", msg.res.CurrentVersion, msg.res.LatestTag))
			return m.applyUpdateCmd("")
		}
		return nil
	}
	m.updateAvailable = ""
	if msg.manual {
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ orbit v%s is up to date (latest %s).", msg.res.CurrentVersion, msg.res.LatestTag))
	}
	return nil
}

func (m *Model) handleUpdateApply(msg updateApplyMsg) {
	m.updateApplying = false
	if msg.err != nil {
		m.addInfo(orchestrator.LError, "✗ Update failed: "+msg.err.Error())
		return
	}
	m.updateAvailable = ""
	if msg.res.AlreadyLatest {
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ orbit v%s is already up to date (latest %s).", msg.res.PreviousVersion, msg.res.NewTag))
		return
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Updated orbit v%s -> %s (%s). Restart orbit after this session to use the new version.", msg.res.PreviousVersion, msg.res.NewTag, msg.res.BinaryPath))
	m.setToastFor(fmt.Sprintf("Updated to %s — restart orbit when ready", msg.res.NewTag), 6*time.Second)
}

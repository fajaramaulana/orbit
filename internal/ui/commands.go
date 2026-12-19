package ui

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *Model) submit(text string) tea.Cmd {
	if shellCmd, attach, ok := ParseInlineBash(text); ok {
		m.addUser(text)
		m.addInfo(orchestrator.LDim, "⏳ Running `"+shellCmd+"`…")
		return tea.Batch(m.switchTab(tabStream), runInlineBashCmd(m.repo.Cwd, shellCmd, attach))
	}
	if strings.HasPrefix(text, "/") {
		return m.runCommand(text)
	}
	if m.commitPreparing {
		m.addInfo(orchestrator.LError, "✗ "+orchestrator.ErrBusy.Error())
		return nil
	}
	if m.eng.Busy() {
		m.addUser("📌 " + text)
		m.eng.EnqueueSteering(text)
		return m.switchTab(tabStream)
	}

	mode := m.eng.ExecMode()
	if mode == orchestrator.ModeDirect || mode == orchestrator.ModeAsk {
		prefix := "⚡ "
		if mode == orchestrator.ModeAsk {
			prefix = "🔍 "
		}
		m.addUser(prefix + text)
		if err := m.eng.RunDirectPrompt(mode, text, ""); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
		}
		return m.switchTab(tabStream)
	}

	var err error
	m.addUser(text)
	if m.await == orchestrator.AwaitDiscovery {
		err = m.eng.Reply(text)
	} else {
		err = m.eng.StartTask(text)
	}
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
	}
	return m.switchTab(tabStream)
}

func (m *Model) runCommand(text string) tea.Cmd {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return nil
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
	report := func(err error) {
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
		}
	}

	switch cmd {
	case "/help", "/h", "/?":
		m.showHelp()
		return m.switchTab(tabStream)
	case "/hotkeys":
		m.showHotkeys()
		return m.switchTab(tabStream)
	case "/commands":
		m.showCommands()
		return m.switchTab(tabStream)
	case "/config":
		m.showConfig()
		return m.switchTab(tabStream)
	case "/status":
		m.showStatus()
		return m.switchTab(tabStream)
	case "/stats":
		m.showStats()
		return m.switchTab(tabStream)
	case "/revert":
		return m.cmdRevert(rest)
	case "/review":
		return m.cmdReview(rest)
	case "/scan":
		return m.cmdScan(rest)
	case "/commit":
		return m.cmdCommit(rest)
	case "/context":
		m.showContext()
		return m.switchTab(tabStream)
	case "/copy":
		return m.cmdCopy(rest)
	case "/reload":
		n, err := m.eng.ReloadConfigAndCommands()
		m.blocks[0].invalidate()
		m.refreshStream(false)
		if err != nil {
			m.addInfo(orchestrator.LWarn, fmt.Sprintf("⚠ Reload completed with warning: %v", err))
		} else {
			m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Reloaded config, repo conventions, and %d custom commands.", n))
		}
		return nil
	case "/update":
		return m.cmdUpdate(rest)
	case "/done":
		m.addUser("/done")
		report(m.eng.FinishDiscovery())
		return m.switchTab(tabStream)
	case "/retry":
		report(m.eng.RetryLast())
		return m.switchTab(tabStream)
	case "/guided-goal", "/gg":
		m.openGoalWizard(rest)
		return nil
	case "/goal":
		if strings.EqualFold(rest, "edit") {
			return m.openGoalEditor()
		}
		if rest == "" || strings.EqualFold(rest, "status") {
			if _, doc := m.eng.ActiveGoal(); strings.TrimSpace(doc) != "" {
				m.add(&block{kind: bkMarkdown, text: doc, final: true})
				m.refreshStream(true)
				return m.switchTab(tabStream)
			}
			if rest == "" {
				m.openGoalWizard("")
				return nil
			}
			m.addInfo(orchestrator.LInfo, "No active Goal contract yet. Run `/guided-goal` to create one.")
			return nil
		}
		m.addUser("🎯 /goal " + rest)
		report(m.eng.StartGuidedGoal(orchestrator.GoalContract{
			Objective: rest,
			ScopeMode: orchestrator.GoalScopeStandard,
			Guided:    true,
		}, 0, false))
		return m.switchTab(tabStream)
	case "/caveman":
		return m.cmdCaveman(rest)
	case "/compress", "/rtk":
		return m.cmdCompress(rest)
	case "/effort":
		return m.cmdEffort(rest)
	case "/economy":
		return m.cmdEconomy(rest)
	case "/budget":
		return m.cmdBudget(rest)
	case "/memory":
		return m.cmdMemory(rest)
	case "/mcp":
		return m.cmdMCP(rest)
	case "/telegram":
		return m.cmdTelegram(rest)
	case "/remember", "/rule":
		return m.cmdRemember(rest)
	case "/skills":
		return m.cmdSkills(rest)
	case "/instincts":
		return m.cmdInstincts(rest)
	case "/evolve":
		return m.cmdEvolve(rest)
	case "/subagent", "/sa":
		return m.cmdSubagent(rest)
	case "/parallel", "/par":
		return m.cmdParallel(rest)
	case "/swarm":
		return m.cmdSwarm(rest)
	case "/agents":
		m.showAgents()
		return m.switchTab(tabStream)
	case "/pin":
		return m.cmdPin(rest)
	case "/unpin":
		return m.cmdUnpin(rest)
	case "/worktree", "/wt":
		return m.cmdWorktree(rest)
	case "/quick", "/q!":
		if rest == "" {
			m.addInfo(orchestrator.LWarn, "usage: /quick <prompt>")
			return nil
		}
		m.addUser("⚡ " + rest)
		report(m.eng.Quick(rest))
		return m.switchTab(tabStream)
	case "/steer":
		if rest == "" {
			m.addInfo(orchestrator.LWarn, "usage: /steer <correction instruction>")
			return nil
		}
		m.addUser("⚡ steer: " + rest)
		if err := m.eng.ImmediateSteer(rest); err != nil {
			report(err)
		}
		return m.switchTab(tabStream)
	case "/mode":
		return m.cmdMode(rest)
	case "/diff":
		return m.switchTab(tabDiff)
	case "/plan":
		return m.switchTab(tabPlan)
	case "/stream":
		return m.switchTab(tabStream)
	case "/verify":
		report(m.eng.Verify())
		return m.switchTab(tabStream)
	case "/resume":
		if m.eng.Busy() {
			report(orchestrator.ErrBusy)
			return nil
		}
		if rest != "" {
			report(m.eng.Resume(rest))
			return m.switchTab(tabStream)
		}
		m.openResumePicker()
		return nil
	case "/tree":
		if m.eng.Busy() {
			report(orchestrator.ErrBusy)
			return nil
		}
		m.openTreePicker()
		return nil
	case "/fork":
		if _, err := m.eng.ForkSession(rest); err != nil {
			report(err)
		}
		return m.switchTab(tabStream)
	case "/rename":
		report(m.eng.RenameSession(rest))
		return nil
	case "/export":
		p, err := m.eng.ExportSession(rest)
		if err != nil {
			report(err)
		} else {
			m.addInfo(orchestrator.LSuccess, "✓ Session exported to "+tildify(p))
		}
		return nil
	case "/rewind":
		if m.eng.Busy() {
			report(orchestrator.ErrBusy)
			return nil
		}
		if rest != "" {
			n, err := strconv.Atoi(rest)
			if err != nil || n <= 0 {
				m.addInfo(orchestrator.LWarn, "usage: /rewind [iteration-number]")
				return nil
			}
			report(m.eng.Rewind(n))
			return m.loadDiff()
		}
		m.openRewindPicker()
		return nil
	case "/compact":
		report(m.eng.Compact(rest))
		return m.switchTab(tabStream)
	case "/handoff":
		if _, err := m.eng.HandoffSession(rest); err != nil {
			report(err)
		}
		return m.switchTab(tabStream)
	case "/provider":
		if len(fields) >= 2 {
			m.applyProvider(fields[1])
			return nil
		}
		m.openProviderPicker()
		return nil
	case "/model", "/models":
		if len(fields) >= 2 {
			sub := strings.ToLower(fields[1])
			switch sub {
			case "plan", "planner":
				if len(fields) < 3 {
					m.addInfo(orchestrator.LWarn, "usage: /model plan <model|default>")
					return nil
				}
				m.applyPhaseModels(fields[2], "")
				return nil
			case "coder", "exec", "execute":
				if len(fields) < 3 {
					m.addInfo(orchestrator.LWarn, "usage: /model coder <model|default>")
					return nil
				}
				m.applyPhaseModels("", fields[2])
				return nil
			case "reset":
				m.applyPhaseModels("default", "default")
				return nil
			}
			heavy := fields[1]
			fast := ""
			if len(fields) >= 3 {
				fast = fields[2]
			}
			m.applyModels(heavy, fast)
			return nil
		}
		provName := m.eng.ProviderName()
		if m.eng.ProviderCapabilities().ListModels {
			m.addInfo(orchestrator.LDim, fmt.Sprintf("loading model list from `%s models`…", provName))
		} else {
			m.addInfo(orchestrator.LDim, fmt.Sprintf("loading preset models for %s…", provName))
		}
		return m.loadModels()
	case "/clear":
		m.clearViewportOnly()
		return m.switchTab(tabStream)
	case "/new":
		report(m.eng.NewTask())
		return m.switchTab(tabStream)
	case "/quit", "/exit", "/q":
		return m.quit()
	}

	if m.tryRunCustomCommand(cmd, rest) {
		return m.switchTab(tabStream)
	}
	m.addInfo(orchestrator.LWarn, "Unknown command: "+cmd+" — type /help or /commands")
	return nil
}

func (m *Model) cmdMode(arg string) tea.Cmd {
	if arg == "" {
		next := m.eng.CycleExecMode()
		m.snap = m.eng.Snapshot()
		m.updatePlaceholder()
		m.addInfo(orchestrator.LInfo, "Execution mode: "+string(next))
		return nil
	}
	mode, ok := orchestrator.ParseExecMode(arg)
	if !ok {
		m.addInfo(orchestrator.LWarn, "usage: /mode [loop|direct|ask]")
		return nil
	}
	m.eng.SetExecMode(mode)
	m.snap = m.eng.Snapshot()
	m.updatePlaceholder()
	m.addInfo(orchestrator.LInfo, "Execution mode: "+string(mode))
	return nil
}

func (m *Model) cmdCaveman(arg string) tea.Cmd {
	if arg == "" {
		cur := m.eng.Config().Caveman
		next := orchestrator.CavemanFull
		switch cur {
		case orchestrator.CavemanFull:
			next = orchestrator.CavemanUltra
		case orchestrator.CavemanUltra:
			next = orchestrator.CavemanOff
		case orchestrator.CavemanLite:
			next = orchestrator.CavemanFull
		}
		arg = next
	}
	if err := m.eng.SetCaveman(arg); err != nil {
		m.addInfo(orchestrator.LWarn, err.Error())
		return nil
	}
	m.snap = m.eng.Snapshot()
	m.addInfo(orchestrator.LSuccess, "🪨 Caveman mode: "+m.snap.Caveman+" (saved to config.toml)")
	return nil
}

func (m *Model) cmdCompress(arg string) tea.Cmd {
	on := !m.eng.Config().TokenCompress
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "true", "1":
		on = true
	case "off", "false", "0":
		on = false
	case "":
	default:
		m.addInfo(orchestrator.LWarn, "usage: /compress [on|off] (alias /rtk)")
		return nil
	}
	if err := m.eng.SetTokenCompress(on); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	m.snap = m.eng.Snapshot()
	state := "OFF"
	if on {
		state = "ON (RTK-style CLI output compressor enabled)"
	}
	m.addInfo(orchestrator.LSuccess, "⚡ Token compress: "+state)
	return nil
}

func (m *Model) applyProvider(name string) {
	err := m.eng.SetProvider(name)
	m.snap = m.eng.Snapshot()
	if len(m.blocks) > 0 {
		m.blocks[0].invalidate()
	}
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return
	}
	cfg := m.eng.Config()
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Provider switched to %s (heavy=%s, fast=%s)", m.eng.ProviderName(), cfg.HeavyModel, cfg.FastModel))
}

func (m *Model) cmdEffort(arg string) tea.Cmd {
	if !m.eng.ProviderCapabilities().Effort {
		m.addInfo(orchestrator.LInfo, fmt.Sprintf("ℹ Provider %s does not support --effort; option is ignored.", m.eng.ProviderName()))
		return nil
	}
	if arg == "" {
		cur := m.eng.Config().Effort
		if cur == "" {
			cur = "auto (dynamic per role/phase)"
		}
		m.addInfo(orchestrator.LInfo, "Current effort: "+cur+" — use `/effort auto|low|medium|high|xhigh|max`")
		return nil
	}
	if err := m.eng.SetEffort(arg); err != nil {
		m.addInfo(orchestrator.LWarn, err.Error())
		return nil
	}
	m.snap = m.eng.Snapshot()
	lbl := m.snap.Effort
	if lbl == "" {
		lbl = "auto"
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Reasoning effort (%s): %s", m.eng.ProviderName(), lbl))
	return nil
}

func (m *Model) cmdEconomy(arg string) tea.Cmd {
	on := !m.eng.Config().EconomyMode
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "true", "1":
		on = true
	case "off", "false", "0":
		on = false
	case "":
	default:
		m.addInfo(orchestrator.LWarn, "usage: /economy [on|off]")
		return nil
	}
	if err := m.eng.SetEconomyMode(on); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	m.snap = m.eng.Snapshot()
	state := "OFF"
	if on {
		state = "ON (fast model for interview/spec/ask/iter-1; Planner & Reviewer stay heavy)"
	}
	m.addInfo(orchestrator.LSuccess, "⚡ Economy mode: "+state)
	return nil
}

func (m *Model) cmdBudget(arg string) tea.Cmd {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		cfg := m.eng.Config()
		snap := m.eng.Snapshot()
		if cfg.MaxSessionTokens > 0 {
			pct := 0
			if cfg.MaxSessionTokens > 0 {
				pct = snap.Tokens * 100 / cfg.MaxSessionTokens
			}
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("💰 Token budget: %s / %s tok (%d%% used)",
				humanInt(snap.Tokens), humanInt(cfg.MaxSessionTokens), pct))
		} else {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("💰 Token budget: unlimited (%s tok used)",
				humanInt(snap.Tokens)))
		}
		return nil
	}
	var next int
	switch strings.ToLower(trimmed) {
	case "off", "0", "none", "unlimited":
		next = 0
	default:
		n, err := strconv.Atoi(trimmed)
		if err != nil || n <= 0 {
			m.addInfo(orchestrator.LWarn, "usage: /budget [tokens|off]")
			return nil
		}
		next = n
	}
	if err := m.eng.SetMaxSessionTokens(next); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	m.snap = m.eng.Snapshot()
	if next == 0 {
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("💰 Token budget: unlimited (%s tok used)", humanInt(m.snap.Tokens)))
	} else {
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("💰 Token budget set to %s tok (%s tok used)", humanInt(next), humanInt(m.snap.Tokens)))
	}
	return nil
}

func (m *Model) cmdMemory(arg string) tea.Cmd {
	fields := strings.Fields(strings.TrimSpace(arg))
	sub := ""
	if len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	switch sub {
	case "":
		next := orchestrator.MemoryBackendLocal
		if m.eng.Config().Memory.IsLocal() {
			next = orchestrator.MemoryBackendOff
		}
		b, err := m.eng.SetMemoryBackend(next)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.snap = m.eng.Snapshot()
		m.addInfo(orchestrator.LSuccess, "🧠 Local memory: "+b+" (saved to config.toml)")
		return nil
	case "show":
		cfg := m.eng.Config()
		txt, err := orchestrator.ReadRepoMemory(m.repo, cfg.Memory.EffectiveMaxBytes())
		p := tildify(orchestrator.MemorySummaryPath(m.repo))
		if err != nil {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("🧠 Local memory: `%s` (cap: %d bytes · %s · %v)", cfg.Memory.Backend, cfg.Memory.EffectiveMaxBytes(), p, err))
			return nil
		}
		md := fmt.Sprintf("### Local Repo Memory (`%s` · cap %d bytes)\n\nPath: `%s`\n\n%s", cfg.Memory.Backend, cfg.Memory.EffectiveMaxBytes(), p, txt)
		m.add(&block{kind: bkMarkdown, text: md, final: true})
		m.refreshStream(true)
		return nil
	case "clear":
		if err := m.eng.ClearRepoMemory(); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.snap = m.eng.Snapshot()
		m.addInfo(orchestrator.LSuccess, "🧠 Local memory cleared for this repository.")
		return nil
	case "cap":
		if len(fields) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /memory cap <bytes>")
			return nil
		}
		n, err := strconv.Atoi(fields[1])
		if err != nil {
			m.addInfo(orchestrator.LWarn, "usage: /memory cap <bytes>")
			return nil
		}
		applied, err := m.eng.SetMemoryMaxBytes(n)
		if err != nil {
			m.addInfo(orchestrator.LWarn, "✗ "+err.Error())
			return nil
		}
		m.snap = m.eng.Snapshot()
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("🧠 Local memory cap: %d bytes (saved to config.toml)", applied))
		return nil
	default:
		b, err := m.eng.SetMemoryBackend(sub)
		if err != nil {
			m.addInfo(orchestrator.LWarn, "usage: /memory [off|local|show|clear|cap <bytes>]")
			return nil
		}
		m.snap = m.eng.Snapshot()
		m.addInfo(orchestrator.LSuccess, "🧠 Local memory: "+b+" (saved to config.toml)")
		return nil
	}
}

func (m *Model) cmdRemember(arg string) tea.Cmd {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "":
		rules := orchestrator.LoadRepoRules(m.repo)
		if rules == "" {
			m.addInfo(orchestrator.LInfo, "No persistent rules for this repo yet. Add one with `/remember <rule>` (saved to "+tildify(orchestrator.RepoRulesPath(m.repo))+").")
			return nil
		}
		m.add(&block{kind: bkMarkdown, text: rules, final: true})
		m.refreshStream(true)
		return m.switchTab(tabStream)
	case "clear":
		if err := orchestrator.ClearRepoRules(m.repo); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
		} else {
			m.addInfo(orchestrator.LSuccess, "✓ Cleared persistent rules for this repo.")
		}
		return nil
	case "edit":
		return m.openRulesEditor()
	default:
		if err := orchestrator.AddRepoRule(m.repo, arg); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
		} else {
			m.addInfo(orchestrator.LSuccess, "✓ Rule saved to "+tildify(orchestrator.RepoRulesPath(m.repo))+" (auto-injected into prompts for this repo).")
		}
		return nil
	}
}

func (m *Model) cmdSkills(arg string) tea.Cmd {
	fields := strings.Fields(strings.TrimSpace(arg))
	sub := ""
	if len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	switch sub {
	case "", "list":
		cfg := m.eng.Config()
		skills := m.eng.Skills()
		state := "enabled"
		if !cfg.Skills.IsEnabled() {
			state = "disabled"
		}
		if len(skills) == 0 {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("🧩 Skills: `%s` (0 loaded · drop ECC `<name>/SKILL.md` packs in `%s`)", state, tildify(orchestrator.SkillsDir())))
			return nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "### On-Demand Skills (`%s` · %d loaded)\n\nPath: `%s`\n\n| Name | Origin | Roles | Description |\n|---|---|---|---|\n",
			state, len(skills), tildify(orchestrator.SkillsDir()))
		for _, sk := range skills {
			origin := sk.Origin
			if origin == "" {
				origin = "-"
			}
			roles := "all"
			if len(sk.Roles) > 0 {
				roles = strings.Join(sk.Roles, ", ")
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", sk.Name, origin, roles, sk.Description)
		}
		m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
		m.refreshStream(true)
		return m.switchTab(tabStream)
	case "show":
		if len(fields) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /skills show <name>")
			return nil
		}
		target := strings.ToLower(strings.TrimSpace(fields[1]))
		for _, sk := range m.eng.Skills() {
			if strings.EqualFold(sk.Name, target) {
				md := fmt.Sprintf("### Skill: `%s`\n\n- **File:** `%s`\n- **Description:** %s\n- **Tags:** %s\n- **Triggers:** %s\n- **Roles:** %s\n\n%s",
					sk.Name, tildify(sk.FilePath), sk.Description,
					strings.Join(sk.Tags, ", "), strings.Join(sk.Triggers, ", "), strings.Join(sk.Roles, ", "),
					sk.Body)
				m.add(&block{kind: bkMarkdown, text: md, final: true})
				m.refreshStream(true)
				return m.switchTab(tabStream)
			}
		}
		m.addInfo(orchestrator.LWarn, "Skill not found: "+target)
		return nil
	case "on", "off":
		enabled := sub == "on"
		if err := m.eng.SetSkillsEnabled(enabled); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.snap = m.eng.Snapshot()
		label := "disabled"
		if enabled {
			label = "enabled"
		}
		m.addInfo(orchestrator.LSuccess, "🧩 On-demand skills: "+label+" (saved to config.toml)")
		return nil
	case "reload":
		n, err := m.eng.ReloadSkills()
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("🧩 Reloaded %d skill(s) from %s", n, tildify(orchestrator.SkillsDir())))
		return nil
	default:
		m.addInfo(orchestrator.LWarn, "usage: /skills [list|show <name>|on|off|reload]")
		return nil
	}
}

func (m *Model) cmdInstincts(arg string) tea.Cmd {
	trimmed := strings.TrimSpace(arg)
	fields := strings.Fields(trimmed)
	sub := ""
	if len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	switch sub {
	case "", "list":
		cfg := m.eng.Config()
		proj, glob, err := m.eng.ListInstincts()
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		state := "off"
		if cfg.Instincts.Enabled {
			state = "on"
		}
		all := append(append([]orchestrator.Instinct(nil), proj...), glob...)
		if len(all) == 0 {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("🧬 Instincts: `%s` (0 stored · add with `/instincts add <when> => <do>`)", state))
			return nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "### Learned Instincts (`%s` · %d project, %d global)\n\n| Scope | Conf | Hits | When | Do | Promoted |\n|---|---|---|---|---|---|\n",
			state, len(proj), len(glob))
		for _, it := range all {
			prom := it.PromotedTo
			if prom == "" {
				prom = "-"
			}
			fmt.Fprintf(&b, "| `%s` | %.2f | %d | %s | %s | %s |\n", it.Scope, it.Confidence, it.Hits, it.Trigger, it.Action, prom)
		}
		m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
		m.refreshStream(true)
		return m.switchTab(tabStream)
	case "on", "off":
		enabled := sub == "on"
		if err := m.eng.SetInstinctsEnabled(enabled); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.snap = m.eng.Snapshot()
		label := "off"
		if enabled {
			label = "on"
		}
		m.addInfo(orchestrator.LSuccess, "🧬 Instincts: "+label+" (saved to config.toml)")
		return nil
	case "add":
		body := strings.TrimSpace(trimmed[len(fields[0]):])
		when, do, ok := strings.Cut(body, "=>")
		if !ok || strings.TrimSpace(when) == "" || strings.TrimSpace(do) == "" {
			m.addInfo(orchestrator.LWarn, "usage: /instincts add <when> => <do>")
			return nil
		}
		inst, err := m.eng.AddManualInstinct(orchestrator.InstinctScopeProject, when, do, 0.7)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("🧬 Saved instinct `%s` (conf %.2f, hits %d)", inst.ID, inst.Confidence, inst.Hits))
		return nil
	case "clear":
		scope := "all"
		if len(fields) >= 2 {
			scope = fields[1]
		}
		if err := m.eng.ClearInstincts(scope); err != nil {
			m.addInfo(orchestrator.LWarn, "✗ "+err.Error())
			return nil
		}
		m.addInfo(orchestrator.LSuccess, "🧬 Cleared instincts ("+scope+").")
		return nil
	default:
		m.addInfo(orchestrator.LWarn, "usage: /instincts [list|on|off|add <when> => <do>|clear [project|global]]")
		return nil
	}
}

func (m *Model) cmdEvolve(arg string) tea.Cmd {
	fields := strings.Fields(strings.TrimSpace(arg))
	sub := "rules"
	if len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	switch sub {
	case "rules":
		n, err := m.eng.EvolveToRules()
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		if n == 0 {
			m.addInfo(orchestrator.LInfo, fmt.Sprintf("🧬 No unpromoted instincts met evolve confidence (≥ %.2f).", m.eng.Config().Instincts.EffectiveEvolveConfidence()))
			return nil
		}
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("🧬 Promoted %d instinct(s) to persistent rules (%s / %s).",
			n, tildify(orchestrator.RepoRulesPath(m.repo)), tildify(orchestrator.GlobalEvolvedRulesPath())))
		return nil
	case "skill":
		if len(fields) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /evolve skill <name>")
			return nil
		}
		p, n, err := m.eng.EvolveToSkill(fields[1])
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("🧩 Promoted %d instinct(s) into skill `%s` (%s)", n, fields[1], tildify(p)))
		return nil
	default:
		m.addInfo(orchestrator.LWarn, "usage: /evolve [rules|skill <name>]")
		return nil
	}
}

func (m *Model) tryRunCustomCommand(cmd, rest string) bool {
	name := strings.TrimPrefix(cmd, "/")
	for _, cc := range m.eng.CustomCommands() {
		if cc.Name != name {
			continue
		}
		if m.eng.Busy() {
			m.addInfo(orchestrator.LError, "✗ "+orchestrator.ErrBusy.Error())
			return true
		}
		args := orchestrator.SplitCommandArgs(rest)
		expanded := orchestrator.ExpandCommandTemplate(cc.Template, args)
		if expanded == "" {
			m.addInfo(orchestrator.LWarn, "Custom command template is empty.")
			return true
		}
		m.addUser(cmd + " " + rest)
		mode := m.eng.ExecMode()
		if parsed, ok := orchestrator.ParseExecMode(cc.Mode); ok {
			mode = parsed
		} else if mode == orchestrator.ModeLoop && m.await != orchestrator.AwaitDiscovery {
			mode = orchestrator.ModeDirect
		}
		if mode == orchestrator.ModeLoop {
			var err error
			if m.await == orchestrator.AwaitDiscovery {
				err = m.eng.Reply(expanded)
			} else {
				err = m.eng.StartTask(expanded)
			}
			if err != nil {
				m.addInfo(orchestrator.LError, "✗ "+err.Error())
			}
			return true
		}
		if err := m.eng.RunDirectPrompt(mode, expanded, cc.Model); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
		}
		return true
	}
	return false
}

func (m *Model) cmdSubagent(rest string) tea.Cmd {
	args := orchestrator.SplitCommandArgs(rest)
	if len(args) == 0 {
		m.addInfo(orchestrator.LWarn, "usage: /subagent [research|review|coder] [--model <id>] <task>")
		return nil
	}
	role := "research"
	modelOverride := ""
	i := 0
	if i < len(args) {
		switch strings.ToLower(args[i]) {
		case "research", "review", "reviewer", "security", "coder", "edit":
			role = strings.ToLower(args[i])
			i++
		}
	}
	if i+1 < len(args) && (args[i] == "--model" || args[i] == "-m") {
		modelOverride = args[i+1]
		i += 2
	}
	task := strings.TrimSpace(strings.Join(args[i:], " "))
	if task == "" {
		m.addInfo(orchestrator.LWarn, "usage: /subagent [research|review|coder] [--model <id>] <task>")
		return nil
	}
	m.addUser("🤖 /subagent " + role + ": " + task)
	if err := m.eng.RunSubagent(role, modelOverride, task); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
	}
	return m.switchTab(tabStream)
}

func (m *Model) cmdParallel(rest string) tea.Cmd {
	parts := strings.Split(rest, ";;")
	m.addUser("⚡ /parallel " + rest)
	if err := m.eng.RunParallelSubagents(parts); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
	}
	return m.switchTab(tabStream)
}

func (m *Model) cmdSwarm(rest string) tea.Cmd {
	parts := strings.Split(rest, ";;")
	m.addUser("🐝 /swarm " + rest)
	if err := m.eng.RunSwarm(parts); err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
	}
	return m.switchTab(tabStream)
}

func (m *Model) showAgents() {
	agents := m.eng.AgentsSnapshot()
	if len(agents) == 0 {
		m.addInfo(orchestrator.LInfo, "No agent/subagent activity in this session yet. Try `/subagent research <task>` or `/parallel <t1> ;; <t2>`.")
		return
	}
	var b strings.Builder
	b.WriteString("### 🤖 Live & History: Agents / Subagents\n\n| Name | Model | Status | Tool / Duration | Tokens | Task |\n|---|---|---|---|---|---|\n")
	for _, a := range agents {
		stIcon := "✓ done"
		switch a.Status {
		case "running":
			stIcon = "⠋ running"
		case "failed":
			stIcon = "✗ failed"
		}
		detail := fmtDur(a.Duration)
		if a.Status == "running" {
			detail = fmtDur(time.Since(a.StartedAt))
			if a.CurrentTool != "" {
				detail = "`" + a.CurrentTool + "` · " + detail
			}
		}
		tok := "-"
		if a.Tokens > 0 {
			tok = humanInt(a.Tokens)
		}
		task := a.Task
		if task == "" {
			task = "-"
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s | %s | %s |\n", a.Name, a.Model, stIcon, detail, tok, task)
	}
	m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
	m.refreshStream(true)
}

func (m *Model) cmdPin(rest string) tea.Cmd {
	if strings.TrimSpace(rest) == "" {
		pins := m.eng.PinnedFiles()
		if len(pins) == 0 {
			m.addInfo(orchestrator.LInfo, "No pinned files yet. Use `/pin <file-path>` to always include a file in context.")
			return nil
		}
		var b strings.Builder
		b.WriteString("### 📌 Pinned Files\n\n")
		for _, p := range pins {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
		m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
		m.refreshStream(true)
		return m.switchTab(tabStream)
	}
	rel, err := m.eng.PinFile(rest)
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return nil
	}
	m.snap = m.eng.Snapshot()
	m.addInfo(orchestrator.LSuccess, "📌 Pinned file `"+rel+"` to session context.")
	return nil
}

func (m *Model) cmdUnpin(rest string) tea.Cmd {
	n := m.eng.UnpinFile(rest)
	m.snap = m.eng.Snapshot()
	if n == 0 {
		m.addInfo(orchestrator.LInfo, "No matching pinned files to unpin.")
		return nil
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Unpinned %d file(s) from context.", n))
	return nil
}

func (m *Model) cmdWorktree(rest string) tea.Cmd {
	args := orchestrator.SplitCommandArgs(rest)
	if len(args) == 0 || strings.EqualFold(args[0], "list") {
		wts, err := orchestrator.ListWorktrees(m.repo.Cwd)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		var b strings.Builder
		b.WriteString("### 🌳 Git Worktrees\n\n| Active | Branch | HEAD | Path |\n|---|---|---|---|\n")
		for _, wt := range wts {
			mark := ""
			if wt.Current {
				mark = "★"
			}
			fmt.Fprintf(&b, "| %s | `%s` | `%s` | `%s` |\n", mark, wt.Branch, wt.Head, tildify(wt.Path))
		}
		b.WriteString("\n> Add: `/worktree add <branch> [path]` · Remove: `/worktree remove <path>`")
		m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
		m.refreshStream(true)
		return m.switchTab(tabStream)
	}
	switch strings.ToLower(args[0]) {
	case "add":
		if len(args) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /worktree add <branch> [path]")
			return nil
		}
		target := ""
		if len(args) >= 3 {
			target = args[2]
		}
		dst, err := orchestrator.AddWorktree(m.repo, args[1], target)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("🌳 Created worktree at `%s` (branch `%s`). Run `orbit -dir %s` to open it.", tildify(dst), args[1], dst))
		return nil
	case "remove", "rm":
		if len(args) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /worktree remove <path>")
			return nil
		}
		if err := orchestrator.RemoveWorktree(m.repo, args[1]); err != nil {
			m.addInfo(orchestrator.LError, "✗ "+err.Error())
			return nil
		}
		m.addInfo(orchestrator.LSuccess, "✓ Removed worktree `"+args[1]+"`.")
		return nil
	default:
		m.addInfo(orchestrator.LWarn, "usage: /worktree [list | add <branch> [path] | remove <path>]")
		return nil
	}
}

func (m *Model) showContext() {
	st := m.eng.ContextStats()
	caps := m.eng.ProviderCapabilities()
	provName := st.Provider
	if provName == "" {
		provName = m.eng.ProviderName()
	}
	conv := "(none)"
	if len(st.ConventionFiles) > 0 {
		conv = strings.Join(st.ConventionFiles, ", ")
	}
	grules := "(none)"
	if len(st.GlobalRuleFiles) > 0 {
		grules = strings.Join(st.GlobalRuleFiles, ", ")
	}
	pins := "(none)"
	if len(st.PinnedFiles) > 0 {
		pins = strings.Join(st.PinnedFiles, ", ")
	}
	filled := clamp((st.Percent+5)/10, 0, 10)
	bar := strings.Repeat("█", filled) + strings.Repeat("░", 10-filled)
	optParts := []string{"caveman: `" + st.Caveman + "`"}
	if caps.Effort {
		effort := st.Effort
		if effort == "" {
			effort = "auto"
		}
		optParts = append(optParts, "effort: `"+effort+"`")
	}
	optParts = append(optParts, fmt.Sprintf("rtk compress: %v", st.TokenCompress))
	optParts = append(optParts, fmt.Sprintf("economy: %v (saved ~%s tok)", st.EconomyMode, humanInt(st.SavedTokens)))
	roleInfo := st.ActiveModel
	if st.ActiveRole != "" {
		roleInfo += " (" + st.ActiveRole + ")"
	}
	skillsState := "disabled"
	if st.SkillsEnabled {
		skillsState = "enabled"
	}
	instState := "off"
	if st.InstinctsEnabled {
		instState = "on"
	}
	md := fmt.Sprintf(
		"### Context Breakdown\n\n"+
			"`[%s]` **%d%%** · **%s / %s tok** (auto-compact: %d%%)\n\n"+
			"| Component | Value |\n"+
			"|---|---|\n"+
			"| Provider | `%s` |\n"+
			"| Active model | `%s` (heavy: `%s` · fast: `%s`) |\n"+
			"| Token optimization | %s |\n"+
			"| Last turn input tokens | %s tok |\n"+
			"| Repo conventions (`AGENTS.md`/`CLAUDE.md`) | %s |\n"+
			"| Local user rules (auto-loaded) | %s (%d bytes) |\n"+
			"| `/remember` rules | %d bytes |\n"+
			"| Pinned files (`/pin`) | %s (%d bytes) |\n"+
			"| Local memory (`/memory`) | `%s` (%d bytes) |\n"+
			"| Skills (`/skills`) | `%s` (%d loaded) |\n"+
			"| Instincts (`/instincts`) | `%s` (%d stored · %d bytes) |\n"+
			"| `GOAL.md` / `SPEC.md` / `PLAN.md` | %d / %d / %d bytes |\n"+
			"| `COMPACT.md` / Feedback / `!bash` | %d / %d / %d bytes |\n\n"+
			"> Use `/pin <file>` to lock important files into context, or `/compact [focus]` to summarize manually.",
		bar, st.Percent, humanInt(st.EstimatedTokens), humanInt(st.ContextWindow), st.AutoCompactPct,
		provName,
		roleInfo, st.HeavyModel, st.FastModel,
		strings.Join(optParts, " · "),
		humanInt(st.LastInputTokens), conv,
		grules, st.GlobalRulesBytes,
		st.RulesBytes,
		pins, st.PinnedBytes,
		st.MemoryBackend, st.MemoryBytes,
		skillsState, st.SkillsCount,
		instState, st.InstinctsCount, st.InstinctsBytes,
		st.GoalBytes, st.SpecBytes, st.PlanBytes,
		st.CompactBytes, st.FeedbackBytes, st.BashBytes)
	m.add(&block{kind: bkMarkdown, text: md, final: true})
	m.refreshStream(true)
}

func (m *Model) showCommands() {
	var b strings.Builder
	b.WriteString("### Slash Commands\n\n| Command | Category | Description |\n|---|---|---|\n")
	for _, c := range builtinCommands {
		name := c.Name
		if c.Args != "" {
			name += " " + c.Args
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", name, c.Category, c.Description)
	}
	customs := m.eng.CustomCommands()
	if len(customs) > 0 {
		fmt.Fprintf(&b, "\n#### Custom Commands (`%s`)\n\n| Command | Mode | Description |\n|---|---|---|\n", tildify(orchestrator.CommandsDir()))
		for _, cc := range customs {
			mode := cc.Mode
			if mode == "" {
				mode = "inherit"
			}
			fmt.Fprintf(&b, "| `/%s` | `%s` | %s |\n", cc.Name, mode, cc.Description)
		}
	}
	m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
	m.refreshStream(true)
}

func (m *Model) showConfig() {
	cfg := m.eng.Config()
	provName := m.eng.ProviderName()
	caps := m.eng.ProviderCapabilities()
	var capParts []string
	if caps.Mode {
		capParts = append(capParts, fmt.Sprintf("**Coder mode:** `%s`", cfg.CoderMode))
	}
	if caps.PrintTimeout {
		capParts = append(capParts, fmt.Sprintf("**Print timeout:** `%s`", cfg.PrintTimeout))
	}
	if caps.Effort {
		eff := cfg.Effort
		if eff == "" {
			eff = "auto"
		}
		capParts = append(capParts, fmt.Sprintf("**Effort:** `%s`", eff))
	}
	capLine := ""
	if len(capParts) > 0 {
		capLine = "\n- " + strings.Join(capParts, " · ")
	}
	budgetLabel := "unlimited"
	if cfg.MaxSessionTokens > 0 {
		budgetLabel = humanInt(cfg.MaxSessionTokens) + " tok"
	}
	md := fmt.Sprintf(`### Global Configuration

- **File:** `+"`%s`"+`
- **Custom commands:** `+"`%s`"+`
- **Provider:** `+"`%s`"+`
- **Heavy model / chain:** `+"`%s`"+` (%s)
- **Fast model / chain:** `+"`%s`"+` (%s)
- **Phase overrides:** planner=`+"`%s`"+` · coder=`+"`%s`"+`
- **MAX_ITER:** %d · **Delay:** %ds · **Reset every:** %d%s
- **Economy mode:** %v · **Auto-compact:** %d%% · **Token budget:** %s
- **Local memory:** `+"`%s`"+` (cap: %d bytes)
- **On-demand skills:** %v (max: %d skills / %d bytes · `+"`%s`"+`)
- **Instincts:** %v (min_conf: %.2f · evolve_conf: %.2f · `+"`%s`"+`)
- **Notifications (OSC 9 / BEL / notify-send):** %v
- **Context window:** %s tok
- **Per-repo overrides:** %d repo(s)

> Edit the file above and run `+"`/reload`"+` to apply without restarting the TUI.`,
		tildify(orchestrator.ConfigPath()),
		tildify(orchestrator.CommandsDir()),
		provName,
		cfg.HeavyModel, strings.Join(cfg.EffectiveHeavyChain(), " → "),
		cfg.FastModel, strings.Join(cfg.EffectiveFastChain(), " → "),
		fallbackStr(cfg.PlannerModel, "default (heavy)"), fallbackStr(cfg.CoderModel, "default (auto)"),
		cfg.MaxIter, cfg.IterDelaySec, cfg.ResetEvery,
		capLine,
		cfg.EconomyMode, cfg.AutoCompactPct, budgetLabel,
		cfg.Memory.Backend, cfg.Memory.EffectiveMaxBytes(),
		cfg.Skills.IsEnabled(), cfg.Skills.EffectiveMaxSkills(), cfg.Skills.EffectiveMaxBytes(), tildify(orchestrator.SkillsDir()),
		cfg.Instincts.Enabled, cfg.Instincts.EffectiveMinConfidence(), cfg.Instincts.EffectiveEvolveConfidence(), tildify(orchestrator.InstinctsDir()),
		cfg.Notifications,
		humanInt(cfg.ContextWindow),
		len(cfg.Repos))
	m.add(&block{kind: bkMarkdown, text: md, final: true})
	m.refreshStream(true)
}

func (m *Model) showStatus() {
	s := m.eng.Snapshot()
	provName := s.Provider
	if provName == "" {
		provName = m.eng.ProviderName()
	}
	rt := orchestrator.BuildRuntimeStatus(os.Getpid(), s, m.repo)
	sessLabel := s.SessionID
	if sessLabel == "" {
		sessLabel = "-"
	}
	if s.SessionName != "" {
		sessLabel += " (" + s.SessionName + ")"
	}
	wtLine := ""
	if m.repo.IsWorktree {
		wtLine = fmt.Sprintf("\n- **Worktree:** `%s` (main repo: `%s`)", m.repo.WorktreeName, tildify(m.repo.MainRepo))
	}
	modelVal := s.Model
	if modelVal == "" {
		modelVal = s.Heavy
	}
	md := fmt.Sprintf(
		"### Runtime Status\n\n"+
			"- **State:** `%s` · **Mode:** `%s` · **Phase:** `%s`\n"+
			"- **Provider:** `%s` · **Model:** `%s` · **Context:** %d%%\n"+
			"- **Folder:** `%s`\n"+
			"- **Branch:** `%s`%s\n"+
			"- **Session:** `%s` · **Iteration:** %d/%d\n"+
			"- **Verify:** `%s` · **Review:** `%s`\n"+
			"- **Status file (`herdr`):** `%s/%d.json`",
		rt.State, s.ExecMode, s.Phase,
		provName, modelVal, s.ContextPct,
		tildify(m.repo.Cwd),
		m.repo.Branch, wtLine,
		sessLabel, s.Iter, s.MaxIter,
		s.Verify, s.Verdict,
		tildify(orchestrator.StatusDir()), rt.PID)
	m.add(&block{kind: bkMarkdown, text: md, final: true})
	m.refreshStream(true)
}

func (m *Model) showHotkeys() {
	md := `### Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| ` + "`Enter`" + ` | Send prompt / queue follow-up while agent is working |
| ` + "`Ctrl+J` / `Alt+Enter` / `\\+Enter`" + ` | Insert newline in input box (works in all terminals) |
| ` + "`Shift+Tab`" + ` | Cycle mode (` + "`LOOP → DIRECT → ASK`" + `) |
| ` + "`Tab`" + ` | Switch tab (` + "`Stream` / `Plan` / `Diff`" + `), or autocomplete ` + "`/`" + ` / ` + "`@file`" + ` |
| ` + "`Alt+S`" + ` | Immediate steer (interrupt active turn & send correction from input) |
| ` + "`Ctrl+R`" + ` | Reverse fuzzy search prompt history |
| ` + "`Ctrl+G`" + ` | Edit prompt in ` + "`$EDITOR`" + ` (or edit ` + "`PLAN.md`" + ` while on Plan/Approval tab) |
| ` + "`Ctrl+V` / `Ctrl+Shift+V`" + ` | Paste PNG image as ` + "`@path`" + ` attachment or paste single/multi-line text |
| ` + "`Alt+C`" + ` | Copy last code block / AI response (` + "`/copy`" + ` picker, ` + "`/copy raw`" + ` plain view) |
| ` + "`Alt+M`" + ` | Toggle mouse capture on/off (drag-select vs native terminal selection) |
| ` + "`F5`" + ` | Retry last turn / iteration (including on ` + "`ERROR`" + ` or ` + "`PAUSED`" + `) |
| ` + "`Ctrl+O`" + ` | Expand / collapse tool & verifier output details |
| ` + "`↑` / `↓`" + ` | Browse prompt history / navigate popup |
| ` + "`PgUp` / `PgDn`" + ` | Scroll viewport |
| ` + "`Ctrl+C`" + ` | Dismiss popup/selection, stop active agent, clear input, or prompt quit confirmation when idle |
| ` + "`!cmd` / `!!cmd`" + ` | Run inline shell (` + "`!`" + ` attaches to context, ` + "`!!`" + ` stays local) |`
	m.add(&block{kind: bkMarkdown, text: md, final: true})
	m.refreshStream(true)
}

func (m *Model) cmdTelegram(rest string) tea.Cmd {
	if m.tgBridge == nil {
		m.addInfo(orchestrator.LWarn, "Telegram bridge tidak aktif. Set [telegram] enabled = true & token di ~/.config/orbit/config.toml atau env ORBIT_TELEGRAM_TOKEN.")
		return nil
	}
	sub := strings.ToLower(strings.TrimSpace(rest))
	switch sub {
	case "", "status":
		m.addInfo(orchestrator.LInfo, m.tgBridge.StatusSummary())
	case "pair":
		code := m.tgBridge.StartPairing()
		m.addInfo(orchestrator.LInfo, fmt.Sprintf("📱 Kirim `/pair %s` ke bot Telegram Anda (berlaku 5 menit).", code))
	case "test":
		b := m.tgBridge
		m.addInfo(orchestrator.LDim, "Mengirim test ping ke Telegram…")
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := b.SendTestMessage(ctx); err != nil {
				return engineMsg{m: orchestrator.InfoMsg{Level: orchestrator.LWarn, Text: "Telegram test gagal: " + err.Error()}}
			}
			return engineMsg{m: orchestrator.InfoMsg{Level: orchestrator.LSuccess, Text: "✓ Telegram test ping terkirim."}}
		}
	default:
		m.addInfo(orchestrator.LWarn, "usage: /telegram [status|test|pair]")
	}
	return nil
}

func (m *Model) cmdScan(rest string) tea.Cmd {
	args := strings.Fields(strings.TrimSpace(rest))
	var staged bool
	switch {
	case len(args) == 0:
		staged = false
	case len(args) == 1 && (args[0] == "staged" || args[0] == "--staged"):
		staged = true
	default:
		m.addInfo(orchestrator.LWarn, "Usage: /scan [staged]")
		return nil
	}
	label := "/scan"
	scope := "working tree"
	if staged {
		label = "/scan staged"
		scope = "staged diff"
	}
	m.addUser(label)
	findings, err := orchestrator.ScanRepoDiffSecrets(m.eng.Context(), m.eng.Repo().Root, staged)
	if err != nil {
		m.addInfo(orchestrator.LError, "✗ "+err.Error())
		return m.switchTab(tabStream)
	}
	if len(findings) == 0 {
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Secret scan clean (%s): no leaked secrets detected.", scope))
	} else {
		m.addInfo(orchestrator.LWarn, fmt.Sprintf("⚠ Secret scan (%s) found %d potential secret(s):\n%s", scope, len(findings), orchestrator.FormatSecretFindings(findings)))
	}
	return m.switchTab(tabStream)
}

func (m *Model) showHelp() {
	var b strings.Builder
	b.WriteString("### Orbit Help\n\n| Command | Description |\n|---|---|\n")
	for _, c := range builtinCommands {
		name := c.Name
		if c.Args != "" {
			name += " " + c.Args
		}
		fmt.Fprintf(&b, "| `%s` | %s |\n", name, c.Description)
	}
	b.WriteString("\n**Modes (`Shift+Tab`):** `LOOP` (full 5 phases) · `DIRECT` (quick edits) · `ASK` (read-only Q&A).\n\n" +
		"**Inline shell:** `!cmd` (output attached to next prompt) · `!!cmd` (local output only).\n\n" +
		"**Shortcuts:** `F5` retry · `Alt+C` copy · `Alt+M` mouse toggle · `Ctrl+R` history search · `Ctrl+G` `$EDITOR` · `Ctrl+V` paste image/text · `Alt+S` immediate steer · `Ctrl+O` expand/collapse tool · `Ctrl+C` stop/quit.\n\n" +
		"**Git policy:** `LOOP`/`ASK` never run `git commit`/`git push`; `DIRECT` and `/quick` allow git operations except deleting branches or repositories.")
	m.add(&block{kind: bkMarkdown, text: b.String(), final: true})
	m.refreshStream(true)
}

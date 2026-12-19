package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

// CommandDef describes one built-in or user-defined slash command in the
// unified command registry.
type CommandDef struct {
	Name        string
	Aliases     []string
	Args        string
	Description string
	Category    string
	NeedsArgs   bool
	Custom      *orchestrator.CustomCommand
}

var builtinCommands = []CommandDef{
	// Session & Navigation
	{Name: "/new", Description: "Start a new task/session and clear the viewport", Category: "Session"},
	{Name: "/clear", Description: "Clear the active viewport without deleting the session", Category: "Session"},
	{Name: "/resume", Args: "[id]", Description: "Resume a paused or rate-limited session", Category: "Session"},
	{Name: "/tree", Description: "Visual session hierarchy picker (parent -> fork)", Category: "Session"},
	{Name: "/fork", Args: "[name]", Description: "Duplicate the active session into a new fork", Category: "Session"},
	{Name: "/rewind", Args: "[iter]", Description: "Restore working tree to a pre-iteration git snapshot", Category: "Session"},
	{Name: "/revert", Args: "<path>", Description: "Revert a single changed file to snapshot/HEAD without losing other edits", Category: "Session", NeedsArgs: true},
	{Name: "/rename", Args: "<name>", Description: "Assign a friendly name to the active session", Category: "Session", NeedsArgs: true},
	{Name: "/export", Args: "[path.md]", Description: "Export session summary to a Markdown file", Category: "Session"},
	{Name: "/quit", Aliases: []string{"/exit", "/q"}, Description: "Exit safely", Category: "Session"},

	// Context & Utilities
	{Name: "/compact", Args: "[focus]", Description: "Compact context with a structured handoff", Category: "Context"},
	{Name: "/handoff", Args: "[focus]", Description: "Spawn a fresh low-context child session with structured handoff", Category: "Context"},
	{Name: "/context", Description: "Visual token breakdown, model, pinned files, conventions & artifacts", Category: "Context"},
	{Name: "/pin", Args: "[file]", Description: "Pin a file so it is always included in every turn & subagent", Category: "Context"},
	{Name: "/unpin", Args: "[file|all]", Description: "Unpin file(s) from active context", Category: "Context"},
	{Name: "/memory", Args: "[off|local|show|clear|cap <bytes>]", Description: "Toggle local session memory (`memory_summary.md`) or inspect/clear it", Category: "Context"},
	{Name: "/copy", Args: "[num|raw|code|all]", Description: "Copy AI response/code block via picker, index, or clean plain-text view", Category: "Context"},
	{Name: "/plan", Description: "Open GOAL.md / SPEC.md / PLAN.md tab", Category: "Context"},
	{Name: "/diff", Description: "Open live git diff tab", Category: "Context"},
	{Name: "/review", Args: "[staged|branch <base>|pr <num>|mr <num>]", Description: "Run read-only AI code review on working, staged, branch, or PR/MR diff", Category: "Context"},
	{Name: "/scan", Args: "[staged]", Description: "Scan working tree or staged diff for leaked secrets", Category: "Context"},
	{Name: "/commit", Args: "[--all|--agent-only|<paths...>]", Description: "Selective AI commit (agent-touched vs all) with confirmation", Category: "Context"},
	{Name: "/verify", Description: "Run local formatter, linter & unit tests", Category: "Context"},

	// Mode & Execution
	{Name: "/guided-goal", Aliases: []string{"/gg"}, Args: "[objective]", Description: "Interactive Guided Goal wizard (DoD, verification, scope, budget)", Category: "Execution"},
	{Name: "/goal", Args: "[objective|status|edit]", Description: "View/edit active GOAL contract or start a quick Guided Goal", Category: "Execution"},
	{Name: "/subagent", Aliases: []string{"/sa"}, Args: "[role] [--model m] <task>", Description: "Run a dedicated subagent (research|review|coder) with live telemetry", Category: "Execution", NeedsArgs: true},
	{Name: "/parallel", Aliases: []string{"/par"}, Args: "<t1> ;; <t2>", Description: "Fan out multiple parallel subagents concurrently", Category: "Execution", NeedsArgs: true},
	{Name: "/swarm", Args: "<t1> ;; <t2>", Description: "Run isolated git-worktree Coder workers concurrently", Category: "Execution", NeedsArgs: true},
	{Name: "/agents", Description: "Show active & recent agents/subagents with models and tokens", Category: "Execution"},
	{Name: "/caveman", Args: "[off|lite|full|ultra]", Description: "Caveman ultra-terse output mode to save tokens", Category: "Optimization"},
	{Name: "/compress", Aliases: []string{"/rtk"}, Args: "[on|off]", Description: "RTK-style CLI output compression before entering AI context", Category: "Optimization"},
	{Name: "/effort", Args: "[auto|low|medium|high|xhigh|max]", Description: "Set reasoning effort (when supported by provider)", Category: "Optimization"},
	{Name: "/economy", Args: "[on|off]", Description: "Toggle economy mode (fast model for interview/spec/ask/iter-1)", Category: "Optimization"},
	{Name: "/budget", Args: "[tokens|off]", Description: "Show or update per-session token budget cap (0/off = unlimited)", Category: "Optimization"},
	{Name: "/mcp", Args: "[list|add|add-json|remove|enable|disable]", Description: "Manage and connect MCP servers via provider CLI", Category: "Extensions"},
	{Name: "/telegram", Args: "[status|test|pair]", Description: "Inspect Telegram bridge, send test ping, or generate /pair code", Category: "Extensions"},
	{Name: "/remember", Aliases: []string{"/rule"}, Args: "[rule|clear|edit]", Description: "Save persistent per-repo correction rules (zero repo clutter)", Category: "Extensions"},
	{Name: "/skills", Args: "[list|show <name>|on|off|reload]", Description: "Inspect, toggle, or reload on-demand ECC SKILL.md packs", Category: "Extensions"},
	{Name: "/instincts", Args: "[list|on|off|add <when> => <do>|clear [project|global]]", Description: "Manage continuous-learning confidence-scored instincts", Category: "Extensions"},
	{Name: "/evolve", Args: "[rules|skill <name>]", Description: "Promote high-confidence instincts into persistent rules or a SKILL.md pack", Category: "Extensions"},
	{Name: "/worktree", Aliases: []string{"/wt"}, Args: "[list|add|remove]", Description: "Manage git worktrees (list, add, or remove)", Category: "Extensions"},
	{Name: "/provider", Args: "[agy|claude|codex|gemini]", Description: "Switch active agent CLI provider", Category: "Execution"},
	{Name: "/model", Aliases: []string{"/models"}, Args: "[heavy] [fast] | plan|coder <model|default>", Description: "Switch heavy/fast or per-phase models", Category: "Execution"},
	{Name: "/mode", Args: "[loop|direct|ask]", Description: "Switch execution mode (LOOP / DIRECT / ASK)", Category: "Execution"},
	{Name: "/quick", Aliases: []string{"/q!"}, Args: "<prompt>", Description: "One-shot fast turn outside the 5-phase loop", Category: "Execution", NeedsArgs: true},
	{Name: "/done", Description: "Finish Discovery phase and generate PLAN.md", Category: "Execution"},
	{Name: "/retry", Description: "Retry last turn or iteration (shortcut: F5)", Category: "Execution"},
	{Name: "/steer", Args: "<instruction>", Description: "Immediate steer: interrupt active turn & apply correction", Category: "Execution", NeedsArgs: true},

	// Config & System
	{Name: "/commands", Description: "List all built-in and custom commands", Category: "System"},
	{Name: "/config", Description: "Show global config.toml location & summary", Category: "System"},
	{Name: "/reload", Description: "Reload config.toml, repo conventions & custom commands", Category: "System"},
	{Name: "/update", Args: "[check|version]", Description: "Check for or install the latest orbit release", Category: "System"},
	{Name: "/status", Description: "Show session runtime status & herdr status file", Category: "System"},
	{Name: "/stats", Description: "Show token, call & duration telemetry by role/model + RTK/Caveman savings", Category: "System"},
	{Name: "/hotkeys", Description: "Show all keyboard shortcuts", Category: "System"},
	{Name: "/help", Aliases: []string{"/h", "/?"}, Description: "Show full help", Category: "System"},
}

const slashPopupMaxRows = 8

type slashPopup struct {
	active    bool
	query     string
	matches   []CommandDef
	cursor    int
	dismissed string
}

// AllCommands returns the merged registry of built-in and custom commands.
func (m *Model) AllCommands() []CommandDef {
	customs := m.eng.CustomCommands()
	out := make([]CommandDef, 0, len(builtinCommands)+len(customs))
	out = append(out, builtinCommands...)
	for i := range customs {
		cc := customs[i]
		needsArgs := strings.Contains(cc.Template, "$ARGUMENTS") || strings.Contains(cc.Template, "$1")
		out = append(out, CommandDef{
			Name:        "/" + cc.Name,
			Args:        "[args]",
			Description: cc.Description,
			Category:    "Custom",
			NeedsArgs:   needsArgs,
			Custom:      &cc,
		})
	}
	return out
}

func (m *Model) updateSlashPopup() {
	if m.mode != modePrompt || m.at.active || m.histSearch.active {
		m.slash.active = false
		return
	}
	val := m.ta.Value()
	if !strings.HasPrefix(val, "/") || strings.ContainsAny(val, " \t\r\n") {
		m.slash.active = false
		m.slash.dismissed = ""
		return
	}
	if m.slash.dismissed != "" && m.slash.dismissed == val {
		m.slash.active = false
		return
	}
	m.slash.dismissed = ""
	q := strings.ToLower(strings.TrimPrefix(val, "/"))
	matches := filterCommands(m.AllCommands(), q)
	if len(matches) == 0 {
		m.slash.active = false
		return
	}
	m.slash.active = true
	m.slash.query = q
	m.slash.matches = matches
	if m.slash.cursor >= len(matches) {
		m.slash.cursor = 0
	}
}

type scoredCmd struct {
	cmd   CommandDef
	score int
}

func filterCommands(cmds []CommandDef, q string) []CommandDef {
	if q == "" {
		return cmds
	}
	var scored []scoredCmd
	for _, c := range cmds {
		name := strings.TrimPrefix(strings.ToLower(c.Name), "/")
		sc := 0
		ok := false
		switch {
		case name == q:
			sc, ok = 2000, true
		case strings.HasPrefix(name, q):
			sc, ok = 1000-len(name), true
		case strings.Contains(name, q):
			sc, ok = 800-len(name), true
		case fuzzySubseqMatch(name, q):
			sc, ok = 600-len(name), true
		case strings.Contains(strings.ToLower(c.Description), q):
			sc, ok = 400-len(name), true
		default:
			for _, al := range c.Aliases {
				an := strings.TrimPrefix(strings.ToLower(al), "/")
				if strings.HasPrefix(an, q) {
					sc, ok = 900-len(an), true
					break
				}
			}
		}
		if ok {
			scored = append(scored, scoredCmd{cmd: c, score: sc})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].cmd.Name < scored[j].cmd.Name
	})
	out := make([]CommandDef, len(scored))
	for i, s := range scored {
		out[i] = s.cmd
	}
	return out
}

func (m *Model) handleSlashPopupKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if !m.slash.active || m.mode != modePrompt {
		return nil, false
	}
	switch k.String() {
	case "up", "ctrl+p":
		if m.slash.cursor > 0 {
			m.slash.cursor--
		}
		return nil, true
	case "down", "ctrl+n":
		if m.slash.cursor < len(m.slash.matches)-1 {
			m.slash.cursor++
		}
		return nil, true
	case "esc":
		m.slash.dismissed = m.ta.Value()
		m.slash.active = false
		return nil, true
	case "tab":
		m.applySelectedSlash(false)
		return nil, true
	case "enter":
		if len(m.slash.matches) == 0 {
			m.slash.active = false
			return nil, true
		}
		m.slash.cursor = clamp(m.slash.cursor, 0, len(m.slash.matches)-1)
		chosen := m.slash.matches[m.slash.cursor]
		cur := strings.TrimSpace(m.ta.Value())
		if cur == chosen.Name || !chosen.NeedsArgs {
			m.slash.active = false
			m.ta.Reset()
			m.ta.SetHeight(1)
			m.recordPromptHistory(chosen.Name)
			return m.runCommand(chosen.Name), true
		}
		m.applySelectedSlash(true)
		return nil, true
	}
	return nil, false
}

func (m *Model) applySelectedSlash(forArgs bool) {
	if !m.slash.active || len(m.slash.matches) == 0 {
		return
	}
	m.slash.cursor = clamp(m.slash.cursor, 0, len(m.slash.matches)-1)
	chosen := m.slash.matches[m.slash.cursor]
	val := chosen.Name
	if chosen.Args != "" || forArgs {
		val += " "
	}
	m.ta.SetValue(val)
	m.ta.CursorEnd()
	m.slash.active = false
}

func (m *Model) renderSlashPopup(w int) string {
	if !m.slash.active || len(m.slash.matches) == 0 {
		return ""
	}
	total := len(m.slash.matches)
	m.slash.cursor = clamp(m.slash.cursor, 0, total-1)
	start := 0
	if m.slash.cursor >= slashPopupMaxRows {
		start = m.slash.cursor - slashPopupMaxRows + 1
	}
	end := min(total, start+slashPopupMaxRows)

	var b strings.Builder
	b.WriteString(sAccent.Render("/ Commands"))
	b.WriteString(sDim.Render("  ↑/↓ select · Tab complete · Enter run · Esc close"))
	b.WriteByte('\n')
	for i := start; i < end; i++ {
		c := m.slash.matches[i]
		name := c.Name
		if c.Args != "" {
			name += " " + c.Args
		}
		badge := ""
		if c.Custom != nil {
			badge = sWarn.Render("[custom] ")
		}
		prefix := "  "
		nameSt := sBold
		if i == m.slash.cursor {
			prefix = sSel.Render("❯ ")
			nameSt = sSel
		}
		line := prefix + nameSt.Render(fmt.Sprintf("%-22s", name)) + " " + badge + sDim.Render(c.Description)
		b.WriteString(truncStr(line, max(12, w-4)))
		b.WriteByte('\n')
	}
	if total > slashPopupMaxRows {
		b.WriteString(sFaint.Render(fmt.Sprintf("  … (%d/%d)", m.slash.cursor+1, total)))
	}
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"

	tea "github.com/charmbracelet/bubbletea"
)

type mcpListMsg struct {
	servers []runner.MCPServer
	raw     string
	err     error
}

type mcpActionMsg struct {
	action string
	out    string
	err    error
}

func (m *Model) loadMCPListCmd() tea.Cmd {
	bin, _ := m.eng.AgyBinary()
	return func() tea.Msg {
		servers, raw, err := runner.ListMCP(context.Background(), bin)
		return mcpListMsg{servers: servers, raw: raw, err: err}
	}
}

func (m *Model) runMCPCmd(args ...string) tea.Cmd {
	bin, _ := m.eng.AgyBinary()
	action := strings.Join(args, " ")
	return func() tea.Msg {
		out, err := runner.RunMCP(context.Background(), bin, args...)
		return mcpActionMsg{action: action, out: out, err: err}
	}
}

func (m *Model) cmdMCP(rest string) tea.Cmd {
	args := orchestrator.SplitCommandArgs(rest)
	if len(args) == 0 || strings.EqualFold(args[0], "list") {
		m.addInfo(orchestrator.LDim, "loading MCP server list from `agy mcp list`…")
		return m.loadMCPListCmd()
	}
	sub := strings.ToLower(args[0])
	switch sub {
	case "add", "remove", "rm", "enable", "disable":
		if sub == "rm" {
			args[0] = "remove"
		}
		if len(args) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /mcp "+args[0]+" <name> [cmdOrUrl args...]")
			return nil
		}
		m.addInfo(orchestrator.LDim, "⏳ Running `agy mcp "+strings.Join(args, " ")+"`…")
		return m.runMCPCmd(args...)
	default:
		m.add(&block{
			kind: bkMarkdown,
			text: "### MCP Management (`agy mcp`)\n\n" +
				"- `/mcp` or `/mcp list` — open interactive MCP server picker\n" +
				"- `/mcp add <name> <cmd|url> [args...]` — add/update an MCP server (stdio / http)\n" +
				"- `/mcp enable <name>` / `/mcp disable <name>` — enable or disable a server\n" +
				"- `/mcp remove <name>` — remove an MCP server\n\n" +
				"Examples:\n```bash\n/mcp add fs npx -y @modelcontextprotocol/server-filesystem .\n/mcp add docs https://example.com/mcp\n```",
			final: true,
		})
		m.refreshStream(true)
		return m.switchTab(tabStream)
	}
}

func (m *Model) handleMCPList(msg mcpListMsg) {
	if msg.err != nil {
		m.addInfo(orchestrator.LError, "✗ "+msg.err.Error())
		return
	}
	if len(msg.servers) == 0 {
		m.addInfo(orchestrator.LInfo, "No MCP servers configured. Add one with `/mcp add <name> <cmd|url> [args...]`.")
		return
	}
	items := make([]pickItem, 0, len(msg.servers))
	for _, s := range msg.servers {
		badge := "ON "
		if !s.Enabled {
			badge = "OFF"
		}
		items = append(items, pickItem{
			label: fmt.Sprintf("[%s] %-16s (%s)", badge, s.Name, s.Transport),
			desc:  oneLine(s.Target),
			value: s.Name + "|" + badge,
		})
	}
	m.openPicker(&picker{
		title: "🔌 MCP Servers (Enter: toggle ON/OFF · d: remove)",
		items: items,
		onSelect: func(m *Model, it pickItem) tea.Cmd {
			name, badge, _ := strings.Cut(it.value, "|")
			action := "disable"
			if strings.TrimSpace(badge) == "OFF" {
				action = "enable"
			}
			m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ agy mcp %s %s…", action, name))
			return m.runMCPCmd(action, name)
		},
		onDelete: func(m *Model, it pickItem) tea.Cmd {
			name, _, _ := strings.Cut(it.value, "|")
			m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ agy mcp remove %s…", name))
			return m.runMCPCmd("remove", name)
		},
	})
}

func (m *Model) handleMCPAction(msg mcpActionMsg) {
	if msg.err != nil {
		m.addInfo(orchestrator.LError, "✗ "+msg.err.Error())
		return
	}
	out := strings.TrimSpace(msg.out)
	if out == "" {
		out = "OK"
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ agy mcp %s → %s", msg.action, oneLine(out)))
}

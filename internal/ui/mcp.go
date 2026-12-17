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
	prov := m.eng.Provider()
	bin, _ := m.eng.ProviderBinary()
	return func() tea.Msg {
		servers, raw, err := runner.ListMCPForProvider(context.Background(), prov, bin)
		return mcpListMsg{servers: servers, raw: raw, err: err}
	}
}

func (m *Model) runMCPCmd(args ...string) tea.Cmd {
	prov := m.eng.Provider()
	bin, _ := m.eng.ProviderBinary()
	action := strings.Join(runner.MaskMCPArgs(args), " ")
	return func() tea.Msg {
		out, err := runner.RunMCPForProvider(context.Background(), prov, bin, args...)
		return mcpActionMsg{action: action, out: out, err: err}
	}
}

func (m *Model) addMCPServersCmd(srvs []runner.MCPServerConfig) tea.Cmd {
	prov := m.eng.Provider()
	bin, _ := m.eng.ProviderBinary()
	names := make([]string, 0, len(srvs))
	for _, s := range srvs {
		names = append(names, s.Name)
	}
	action := "add " + strings.Join(names, ", ")
	return func() tea.Msg {
		results, err := runner.AddMCPServersForProvider(context.Background(), prov, bin, srvs)
		if err != nil {
			return mcpActionMsg{action: action, err: err}
		}
		parts := make([]string, 0, len(results))
		for _, r := range results {
			if r.Method == "config" && r.ConfigPath != "" {
				parts = append(parts, fmt.Sprintf("%s (config: %s)", r.Server, r.ConfigPath))
			} else if r.Output != "" {
				parts = append(parts, fmt.Sprintf("%s (%s: %s)", r.Server, r.Method, oneLine(r.Output)))
			} else {
				parts = append(parts, fmt.Sprintf("%s (%s)", r.Server, r.Method))
			}
		}
		return mcpActionMsg{action: action, out: strings.Join(parts, "; ")}
	}
}

func splitFirstToken(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	idx := strings.IndexAny(s, " \t\r\n")
	if idx < 0 {
		return s, ""
	}
	return s[:idx], strings.TrimSpace(s[idx+1:])
}

func maskMCPCommandInput(s string) string {
	trim := strings.TrimSpace(s)
	cmd, rest := splitFirstToken(trim)
	if !strings.EqualFold(cmd, "/mcp") || rest == "" {
		return s
	}
	sub, tail := splitFirstToken(rest)
	switch strings.ToLower(sub) {
	case "add":
		args := orchestrator.SplitCommandArgs(rest)
		return "/mcp " + strings.Join(runner.MaskMCPArgs(args), " ")
	case "add-json":
		if tail == "" {
			return s
		}
		if _, err := runner.ParseMCPJSON(tail); err != nil {
			return "/mcp add-json [redacted]"
		}
		masked, err := runner.MaskMCPJSON(tail)
		if err != nil {
			return "/mcp add-json [redacted]"
		}
		return "/mcp add-json " + masked
	default:
		return s
	}
}

func (m *Model) cmdMCP(rest string) tea.Cmd {
	provName := m.eng.ProviderName()
	if !m.eng.ProviderCapabilities().MCP {
		m.addInfo(orchestrator.LInfo, fmt.Sprintf("ℹ Provider %s does not support MCP management via orbit.", provName))
		return nil
	}
	sub, tail := splitFirstToken(rest)
	if sub == "" || strings.EqualFold(sub, "list") {
		m.addInfo(orchestrator.LDim, fmt.Sprintf("loading MCP server list from `%s mcp list`…", provName))
		return m.loadMCPListCmd()
	}
	switch strings.ToLower(sub) {
	case "add":
		args := orchestrator.SplitCommandArgs(rest)
		if len(args) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /mcp add [--env KEY=VAL ...] <name> <cmd|url> [args...]")
			return nil
		}
		srv, err := runner.ParseMCPAddArgs(args[1:])
		if err != nil {
			m.addInfo(orchestrator.LWarn, err.Error())
			return nil
		}
		m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ Adding MCP server %s (%s)…", runner.FormatMCPServerSummary(srv), provName))
		return m.addMCPServersCmd([]runner.MCPServerConfig{srv})
	case "add-json":
		if tail == "" {
			m.addInfo(orchestrator.LWarn, `usage: /mcp add-json {"mcpServers":{"name":{"command":"...","args":[...],"env":{...}}}}`)
			return nil
		}
		srvs, err := runner.ParseMCPJSON(tail)
		if err != nil {
			m.addInfo(orchestrator.LWarn, err.Error())
			return nil
		}
		summaries := make([]string, 0, len(srvs))
		for _, s := range srvs {
			summaries = append(summaries, runner.FormatMCPServerSummary(s))
		}
		m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ Adding MCP server(s) %s (%s)…", strings.Join(summaries, ", "), provName))
		return m.addMCPServersCmd(srvs)
	case "remove", "rm", "enable", "disable":
		args := orchestrator.SplitCommandArgs(rest)
		if strings.EqualFold(args[0], "rm") {
			args[0] = "remove"
		}
		if len(args) < 2 {
			m.addInfo(orchestrator.LWarn, "usage: /mcp "+args[0]+" <name>")
			return nil
		}
		m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ Running `%s mcp %s`…", provName, strings.Join(args, " ")))
		return m.runMCPCmd(args...)
	default:
		m.add(&block{
			kind: bkMarkdown,
			text: fmt.Sprintf("### MCP Management (`%s mcp`)\n\n", provName) +
				"- `/mcp` or `/mcp list` — open interactive MCP server picker\n" +
				"- `/mcp add [-e KEY=VAL] [-H \"K: V\"] [-t stdio|http] <name> <cmd|url> [args...]` — add/update an MCP server\n" +
				"- `/mcp add-json <json>` — import `{\"mcpServers\": {...}}` JSON config (e.g. Atlassian/Docker)\n" +
				"- `/mcp enable <name>` / `/mcp disable <name>` — enable or disable a server\n" +
				"- `/mcp remove <name>` — remove an MCP server\n\n" +
				"Examples:\n```bash\n/mcp add -e JIRA_API_TOKEN=xxx mcp-atlassian -- docker run -i --rm -e JIRA_API_TOKEN ghcr.io/sooperset/mcp-atlassian:latest\n/mcp add-json {\"mcpServers\":{\"mcp-atlassian\":{\"command\":\"docker\",\"args\":[\"run\",\"-i\",\"--rm\",\"-e\",\"JIRA_URL\",\"ghcr.io/sooperset/mcp-atlassian:latest\"],\"env\":{\"JIRA_URL\":\"https://aplikasi.atlassian.net\"}}}}\n/mcp add docs https://example.com/mcp\n```",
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
			m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ %s mcp %s %s…", m.eng.ProviderName(), action, name))
			return m.runMCPCmd(action, name)
		},
		onDelete: func(m *Model, it pickItem) tea.Cmd {
			name, _, _ := strings.Cut(it.value, "|")
			m.addInfo(orchestrator.LDim, fmt.Sprintf("⏳ %s mcp remove %s…", m.eng.ProviderName(), name))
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
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ %s mcp %s → %s", m.eng.ProviderName(), msg.action, oneLine(out)))
}

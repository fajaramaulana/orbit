package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// MCPServer describes one configured MCP server reported by `agy mcp list`.
type MCPServer struct {
	Name      string
	Enabled   bool
	Transport string
	Target    string
	Raw       string
}

// RunMCP invokes `agy mcp <args...>` via the official CLI binary.
func RunMCP(ctx context.Context, binary string, args ...string) (string, error) {
	return runSubcommandMCP(ctx, &agyProvider{}, binary, args...)
}

// RunMCPForProvider invokes `<provider> mcp <args...>` when the provider supports MCP.
func RunMCPForProvider(ctx context.Context, prov Provider, binary string, args ...string) (string, error) {
	if prov == nil {
		return RunMCP(ctx, binary, args...)
	}
	if !prov.Capabilities().MCP {
		return "", fmt.Errorf("%s provider does not support mcp subcommand", prov.Name())
	}
	return prov.RunMCP(ctx, binary, args...)
}

func runSubcommandMCP(ctx context.Context, prov Provider, binary string, args ...string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("empty mcp subcommand")
	}
	if err := validateExtraArgs(args); err != nil {
		return "", err
	}
	if err := validateEnvSlice(os.Environ()); err != nil {
		return "", err
	}
	if binary == "" {
		var err error
		binary, err = prov.FindBinary()
		if err != nil {
			return "", err
		}
	} else if err := prov.ValidateBinary(binary); err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	fullArgs := append([]string{"mcp"}, args...)
	cmd := exec.CommandContext(runCtx, binary, fullArgs...)
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			return text, fmt.Errorf("%s mcp %s: %s (%w)", prov.Name(), args[0], text, err)
		}
		return "", fmt.Errorf("%s mcp %s: %w", prov.Name(), args[0], err)
	}
	return text, nil
}

// ListMCP runs `agy mcp list` and parses the configured MCP servers.
func ListMCP(ctx context.Context, binary string) ([]MCPServer, string, error) {
	raw, err := RunMCP(ctx, binary, "list")
	if err != nil {
		return nil, raw, err
	}
	return ParseMCPList(raw), raw, nil
}

// ListMCPForProvider runs `<provider> mcp list` and parses the configured MCP servers.
func ListMCPForProvider(ctx context.Context, prov Provider, binary string) ([]MCPServer, string, error) {
	raw, err := RunMCPForProvider(ctx, prov, binary, "list")
	if err != nil {
		return nil, raw, err
	}
	return ParseMCPList(raw), raw, nil
}

// ParseMCPList defensively parses `agy mcp list` output into MCPServer entries.
func ParseMCPList(raw string) []MCPServer {
	var out []MCPServer
	for ln := range strings.SplitSeq(strings.ReplaceAll(raw, "\r", ""), "\n") {
		trim := strings.TrimSpace(ln)
		if trim == "" {
			continue
		}
		low := strings.ToLower(trim)
		if strings.HasPrefix(low, "no mcp") || strings.HasPrefix(low, "configured mcp") || strings.HasPrefix(low, "name ") || strings.HasPrefix(trim, "---") {
			continue
		}
		clean := strings.TrimLeft(trim, "-*• ")
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}

		var name, rest string
		if n, r, ok := strings.Cut(clean, ":"); ok && !strings.ContainsAny(strings.TrimSpace(n), " \t") {
			name = strings.TrimSpace(n)
			rest = strings.TrimSpace(r)
		} else {
			fields := strings.Fields(clean)
			if len(fields) == 0 {
				continue
			}
			name = fields[0]
			rest = strings.TrimSpace(strings.TrimPrefix(clean, name))
		}
		if name == "" {
			continue
		}
		enabled := !strings.Contains(low, "disabled") && !strings.Contains(low, "[off]")
		transport := "stdio"
		if strings.Contains(low, "http://") || strings.Contains(low, "https://") || strings.Contains(low, "(http)") || strings.Contains(low, "[http]") {
			transport = "http"
		}
		out = append(out, MCPServer{
			Name:      name,
			Enabled:   enabled,
			Transport: transport,
			Target:    rest,
			Raw:       trim,
		})
	}
	return out
}

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// MCPServer describes one configured MCP server reported by `agy mcp list`.
type MCPServer struct {
	Name      string
	Enabled   bool
	Transport string
	Target    string
	Raw       string
}

// MCPServerConfig describes an MCP server entry for CLI or config-file registration.
type MCPServerConfig struct {
	Name     string            `json:"-"`
	Type     string            `json:"type,omitempty"`
	Command  string            `json:"command,omitempty"`
	Args     []string          `json:"args,omitempty"`
	URL      string            `json:"url,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Disabled bool              `json:"disabled,omitempty"`
}

// MCPAddResult describes the outcome of adding/updating an MCP server.
type MCPAddResult struct {
	Server     string
	Method     string // "cli" | "config"
	ConfigPath string
	Output     string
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
	text := MaskMCPText(strings.TrimSpace(string(out)), extractMCPSecretValues(args))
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

// ParseMCPAddArgs parses `/mcp add` arguments (without the leading "add" token)
// into an MCPServerConfig. Flags (-e/--env, -H/--header, -t/--type/--transport)
// are parsed only before <commandOrUrl> or `--`; all tokens after <commandOrUrl>
// or `--` are preserved verbatim in Args (e.g. `docker run -e JIRA_URL ...`).
func ParseMCPAddArgs(args []string) (MCPServerConfig, error) {
	var srv MCPServerConfig
	var positionals []string
	stopFlags := false

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !stopFlags && len(positionals) < 2 {
			if tok == "--" {
				stopFlags = true
				continue
			}
			if _, val, ok := parseMCPFlagValue(args, &i, "-e", "--env"); ok {
				k, v, hasEq := strings.Cut(val, "=")
				if !hasEq {
					return MCPServerConfig{}, errors.New("invalid env flag: expected KEY=VALUE")
				}
				if strings.TrimSpace(k) == "" || strings.ContainsAny(k, " \t\r\n") {
					return MCPServerConfig{}, fmt.Errorf("invalid env %q: expected KEY=VALUE (key must be non-empty without whitespace)", k+"=***")
				}
				if srv.Env == nil {
					srv.Env = make(map[string]string)
				}
				srv.Env[strings.TrimSpace(k)] = v
				continue
			}
			if _, val, ok := parseMCPFlagValue(args, &i, "-H", "--header"); ok {
				k, v, hasColon := strings.Cut(val, ":")
				if !hasColon {
					return MCPServerConfig{}, errors.New("invalid header flag: expected KEY: VALUE")
				}
				if strings.TrimSpace(k) == "" {
					return MCPServerConfig{}, fmt.Errorf("invalid header %q: expected KEY: VALUE", k+": ***")
				}
				if srv.Headers == nil {
					srv.Headers = make(map[string]string)
				}
				srv.Headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
				continue
			}
			if _, val, ok := parseMCPFlagValue(args, &i, "-t", "--type", "--transport"); ok {
				srv.Type = strings.ToLower(strings.TrimSpace(val))
				continue
			}
			if isMCPMissingValueFlag(tok) {
				return MCPServerConfig{}, fmt.Errorf("missing value for flag %s", tok)
			}
			if strings.HasPrefix(tok, "-") {
				return MCPServerConfig{}, fmt.Errorf("unknown flag %q (use -- before command if it starts with -)", tok)
			}
		}

		positionals = append(positionals, tok)
	}

	if len(positionals) < 2 {
		return MCPServerConfig{}, errors.New("usage: /mcp add [--env KEY=VAL ...] <name> <command|url> [args...]")
	}

	srv.Name = strings.TrimSpace(positionals[0])
	target := positionals[1]
	if len(positionals) > 2 {
		srv.Args = append([]string(nil), positionals[2:]...)
	}

	isHTTP := strings.HasPrefix(strings.ToLower(target), "http://") || strings.HasPrefix(strings.ToLower(target), "https://")
	if srv.Type == "" {
		if isHTTP {
			srv.Type = "http"
		} else {
			srv.Type = "stdio"
		}
	}
	if srv.Type == "http" || srv.Type == "sse" || srv.Type == "streamable-http" || isHTTP {
		srv.URL = target
	} else {
		srv.Command = target
	}

	if err := validateMCPServerConfig(srv); err != nil {
		return MCPServerConfig{}, err
	}
	return srv, nil
}

func isMCPMissingValueFlag(tok string) bool {
	switch tok {
	case "-e", "--env", "-H", "--header", "-t", "--type", "--transport":
		return true
	default:
		return false
	}
}

func parseMCPFlagValue(args []string, idx *int, names ...string) (string, string, bool) {
	tok := args[*idx]
	for _, name := range names {
		if tok == name {
			if *idx+1 >= len(args) {
				return "", "", false
			}
			*idx++
			return name, args[*idx], true
		}
		if strings.HasPrefix(tok, name+"=") {
			return name, strings.TrimPrefix(tok, name+"="), true
		}
	}
	return "", "", false
}

type mcpJSONEntry struct {
	Type      string            `json:"type,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	URL       string            `json:"url,omitempty"`
	ServerURL string            `json:"serverUrl,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Disabled  bool              `json:"disabled,omitempty"`
}

func (e mcpJSONEntry) toConfig(name string) MCPServerConfig {
	url := strings.TrimSpace(e.URL)
	if url == "" {
		url = strings.TrimSpace(e.ServerURL)
	}
	typ := strings.ToLower(strings.TrimSpace(e.Type))
	if typ == "" {
		if url != "" {
			typ = "http"
		} else {
			typ = "stdio"
		}
	}
	return MCPServerConfig{
		Name:     strings.TrimSpace(name),
		Type:     typ,
		Command:  strings.TrimSpace(e.Command),
		Args:     append([]string(nil), e.Args...),
		URL:      url,
		Env:      mapsClone(e.Env),
		Headers:  mapsClone(e.Headers),
		Disabled: e.Disabled,
	}
}

func mapsClone(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ParseMCPJSON parses a `/mcp add-json` payload into one or more MCPServerConfig entries.
// Supports:
//  1. `{"mcpServers": {"<name>": {...}, ...}}`
//  2. `<name> {<single-server-json>}`
//  3. `{"<name>": {"command"|"url"|"serverUrl": ...}}`
func ParseMCPJSON(raw string) ([]MCPServerConfig, error) {
	s := stripMarkdownCodeFence(strings.TrimSpace(raw))
	if s == "" {
		return nil, errors.New("empty JSON payload")
	}

	// Form 2: `<name> {...}`
	if !strings.HasPrefix(s, "{") {
		idx := strings.IndexAny(s, " \t\r\n")
		if idx <= 0 {
			return nil, errors.New("expected JSON object or `<name> <json>`")
		}
		name := strings.TrimSpace(s[:idx])
		jsonPart := strings.TrimSpace(s[idx+1:])
		if !strings.HasPrefix(jsonPart, "{") {
			return nil, errors.New("expected JSON object after server name")
		}
		var entry mcpJSONEntry
		if err := json.Unmarshal([]byte(jsonPart), &entry); err != nil {
			return nil, fmt.Errorf("invalid MCP JSON for %q: %w", name, err)
		}
		srv := entry.toConfig(name)
		if err := validateMCPServerConfig(srv); err != nil {
			return nil, err
		}
		return []MCPServerConfig{srv}, nil
	}

	// Form 1: `{"mcpServers": {...}}`
	var wrapper struct {
		MCPServers map[string]mcpJSONEntry `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(s), &wrapper); err == nil && wrapper.MCPServers != nil {
		if len(wrapper.MCPServers) == 0 {
			return nil, errors.New("mcpServers object is empty")
		}
		return entriesMapToConfigs(wrapper.MCPServers)
	}

	// Form 3: `{"<name>": {...}}`
	var direct map[string]mcpJSONEntry
	if err := json.Unmarshal([]byte(s), &direct); err != nil {
		return nil, fmt.Errorf("invalid MCP JSON: %w", err)
	}
	if len(direct) == 0 {
		return nil, errors.New("no MCP servers found in JSON")
	}
	return entriesMapToConfigs(direct)
}

func entriesMapToConfigs(m map[string]mcpJSONEntry) ([]MCPServerConfig, error) {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)

	out := make([]MCPServerConfig, 0, len(names))
	for _, name := range names {
		srv := m[name].toConfig(name)
		if err := validateMCPServerConfig(srv); err != nil {
			return nil, fmt.Errorf("server %q: %w", name, err)
		}
		out = append(out, srv)
	}
	return out, nil
}

func stripMarkdownCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	} else {
		return strings.TrimSpace(strings.TrimPrefix(s, "```"))
	}
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "```") {
		s = strings.TrimSpace(strings.TrimSuffix(s, "```"))
	}
	return s
}

func validateMCPServerConfig(srv MCPServerConfig) error {
	if strings.TrimSpace(srv.Name) == "" {
		return errors.New("server name is required")
	}
	if strings.ContainsAny(srv.Name, " \t\r\n") {
		return fmt.Errorf("server name %q must not contain whitespace", srv.Name)
	}
	if strings.TrimSpace(srv.Command) == "" && strings.TrimSpace(srv.URL) == "" {
		return errors.New("either command or url is required")
	}
	if len(srv.Env) > 0 {
		envSlice := make([]string, 0, len(srv.Env))
		for k, v := range srv.Env {
			if strings.TrimSpace(k) == "" || strings.ContainsAny(k, " =\t\r\n") {
				return fmt.Errorf("invalid env key %q", k)
			}
			envSlice = append(envSlice, k+"="+v)
		}
		if err := validateEnvSlice(envSlice); err != nil {
			return err
		}
	}
	return nil
}

// MaskMCPArgs returns a copy of args with env/header secret values replaced by `***`.
// Only flags before `<commandOrUrl>` or `--` are masked; pass-through args like
// `docker run -e JIRA_URL` remain intact.
func MaskMCPArgs(args []string) []string {
	out := append([]string(nil), args...)
	if len(out) == 0 {
		return out
	}
	start := 0
	if strings.EqualFold(out[0], "add") {
		start = 1
	}
	stopFlags := false
	positionals := 0
	for i := start; i < len(out); i++ {
		tok := out[i]
		if !stopFlags && positionals < 2 {
			if tok == "--" {
				stopFlags = true
				continue
			}
			if tok == "-e" || tok == "--env" {
				if i+1 < len(out) {
					i++
					if k, _, ok := strings.Cut(out[i], "="); ok {
						out[i] = k + "=***"
					} else {
						out[i] = "***"
					}
				}
				continue
			}
			if strings.HasPrefix(tok, "-e=") || strings.HasPrefix(tok, "--env=") {
				prefix, val, _ := strings.Cut(tok, "=")
				if k, _, ok := strings.Cut(val, "="); ok {
					out[i] = prefix + "=" + k + "=***"
				} else {
					out[i] = prefix + "=***"
				}
				continue
			}
			if tok == "-H" || tok == "--header" {
				if i+1 < len(out) {
					i++
					if k, _, ok := strings.Cut(out[i], ":"); ok {
						out[i] = k + ": ***"
					} else {
						out[i] = "***"
					}
				}
				continue
			}
			if strings.HasPrefix(tok, "-H=") || strings.HasPrefix(tok, "--header=") {
				prefix, val, _ := strings.Cut(tok, "=")
				if k, _, ok := strings.Cut(val, ":"); ok {
					out[i] = prefix + "=" + k + ": ***"
				} else {
					out[i] = prefix + "=***"
				}
				continue
			}
			if tok == "-t" || tok == "--type" || tok == "--transport" {
				if i+1 < len(out) {
					i++
				}
				continue
			}
			if strings.HasPrefix(tok, "-") {
				continue
			}
		}
		positionals++
	}
	return out
}

func extractMCPSecretValues(args []string) []string {
	var secrets []string
	start := 0
	if len(args) > 0 && strings.EqualFold(args[0], "add") {
		start = 1
	}
	stopFlags := false
	positionals := 0
	for i := start; i < len(args); i++ {
		tok := args[i]
		if !stopFlags && positionals < 2 {
			if tok == "--" {
				stopFlags = true
				continue
			}
			if tok == "-e" || tok == "--env" {
				if i+1 < len(args) {
					i++
					if _, v, ok := strings.Cut(args[i], "="); ok && v != "" {
						secrets = append(secrets, v)
					}
				}
				continue
			}
			if strings.HasPrefix(tok, "-e=") || strings.HasPrefix(tok, "--env=") {
				_, val, _ := strings.Cut(tok, "=")
				if _, v, ok := strings.Cut(val, "="); ok && v != "" {
					secrets = append(secrets, v)
				}
				continue
			}
			if tok == "-H" || tok == "--header" {
				if i+1 < len(args) {
					i++
					if _, v, ok := strings.Cut(args[i], ":"); ok {
						if vt := strings.TrimSpace(v); vt != "" {
							secrets = append(secrets, vt)
						}
					}
				}
				continue
			}
			if strings.HasPrefix(tok, "-H=") || strings.HasPrefix(tok, "--header=") {
				_, val, _ := strings.Cut(tok, "=")
				if _, v, ok := strings.Cut(val, ":"); ok {
					if vt := strings.TrimSpace(v); vt != "" {
						secrets = append(secrets, vt)
					}
				}
				continue
			}
			if tok == "-t" || tok == "--type" || tok == "--transport" {
				if i+1 < len(args) {
					i++
				}
				continue
			}
			if strings.HasPrefix(tok, "-") {
				continue
			}
		}
		positionals++
	}
	return secrets
}

func extractServerSecrets(srv MCPServerConfig) []string {
	var secrets []string
	for _, v := range srv.Env {
		if v != "" {
			secrets = append(secrets, v)
		}
	}
	for _, v := range srv.Headers {
		if vt := strings.TrimSpace(v); vt != "" {
			secrets = append(secrets, vt)
		}
	}
	return secrets
}

func isTrivialMCPValue(s string) bool {
	t := strings.TrimSpace(s)
	if len(t) <= 2 {
		return true
	}
	switch strings.ToLower(t) {
	case "true", "false", "yes", "no", "null", "none":
		return true
	}
	return false
}

// MaskMCPText replaces non-trivial secret values in text with `***`.
// Short/boolean literals (e.g. "0", "1", "true", "false") are skipped to avoid
// corrupting unrelated text such as exit codes or JSON booleans.
func MaskMCPText(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	seen := make(map[string]struct{}, len(secrets))
	uniq := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" || s == "***" || isTrivialMCPValue(s) {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		uniq = append(uniq, s)
	}
	sort.Slice(uniq, func(i, j int) bool {
		return len(uniq[i]) > len(uniq[j])
	})
	for _, s := range uniq {
		text = strings.ReplaceAll(text, s, "***")
	}
	return text
}

// MaskMCPJSON structurally replaces values inside `env` and `headers` objects
// of a `/mcp add-json` payload with `"***"`, leaving unrelated fields (such as
// `"disabled": false` or command args) intact.
func MaskMCPJSON(raw string) (string, error) {
	s := stripMarkdownCodeFence(strings.TrimSpace(raw))
	if s == "" {
		return "", errors.New("empty JSON payload")
	}
	maskServerObj := func(obj map[string]any) {
		for _, field := range []string{"env", "headers"} {
			if m, ok := obj[field].(map[string]any); ok {
				for k := range m {
					m[k] = "***"
				}
			}
		}
	}

	if !strings.HasPrefix(s, "{") {
		idx := strings.IndexAny(s, " \t\r\n")
		if idx <= 0 {
			return "", errors.New("expected JSON object or `<name> <json>`")
		}
		name := strings.TrimSpace(s[:idx])
		jsonPart := strings.TrimSpace(s[idx+1:])
		if !strings.HasPrefix(jsonPart, "{") {
			return "", errors.New("expected JSON object after server name")
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(jsonPart), &obj); err != nil {
			return "", err
		}
		maskServerObj(obj)
		b, err := json.Marshal(obj)
		if err != nil {
			return "", err
		}
		return name + " " + string(b), nil
	}

	var root map[string]any
	if err := json.Unmarshal([]byte(s), &root); err != nil {
		return "", err
	}
	if root == nil {
		return "", errors.New("empty JSON object")
	}
	if srvs, ok := root["mcpServers"].(map[string]any); ok {
		for _, v := range srvs {
			if obj, ok := v.(map[string]any); ok {
				maskServerObj(obj)
			}
		}
	} else {
		for _, v := range root {
			if obj, ok := v.(map[string]any); ok {
				maskServerObj(obj)
			}
		}
	}
	b, err := json.Marshal(root)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// FormatMCPServerSummary returns a concise summary of srv with secret values masked.
func FormatMCPServerSummary(srv MCPServerConfig) string {
	typ := srv.Type
	if typ == "" {
		if srv.URL != "" {
			typ = "http"
		} else {
			typ = "stdio"
		}
	}
	target := srv.Command
	if srv.URL != "" {
		target = srv.URL
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("%s: %s", typ, target))
	if len(srv.Env) > 0 {
		keys := make([]string, 0, len(srv.Env))
		for k := range srv.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		envParts := make([]string, 0, len(keys))
		for _, k := range keys {
			envParts = append(envParts, k+"=***")
		}
		parts = append(parts, "env: "+strings.Join(envParts, ", "))
	}
	if len(srv.Headers) > 0 {
		keys := make([]string, 0, len(srv.Headers))
		for k := range srv.Headers {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		hdrParts := make([]string, 0, len(keys))
		for _, k := range keys {
			hdrParts = append(hdrParts, k+"=***")
		}
		parts = append(parts, "headers: "+strings.Join(hdrParts, ", "))
	}
	return fmt.Sprintf("%s (%s)", srv.Name, strings.Join(parts, ", "))
}

func buildMCPAddCLIArgs(providerName string, srv MCPServerConfig) []string {
	envKeys := make([]string, 0, len(srv.Env))
	for k := range srv.Env {
		envKeys = append(envKeys, k)
	}
	slices.Sort(envKeys)

	hdrKeys := make([]string, 0, len(srv.Headers))
	for k := range srv.Headers {
		hdrKeys = append(hdrKeys, k)
	}
	slices.Sort(hdrKeys)

	if strings.EqualFold(providerName, "codex") {
		if srv.URL != "" {
			return []string{"add", srv.Name, "--url", srv.URL}
		}
		args := []string{"add", srv.Name}
		for _, k := range envKeys {
			args = append(args, "--env", k+"="+srv.Env[k])
		}
		args = append(args, "--", srv.Command)
		args = append(args, srv.Args...)
		return args
	}

	// agy & claude
	args := []string{"add"}
	if srv.Type != "" {
		args = append(args, "-t", srv.Type)
	}
	for _, k := range hdrKeys {
		args = append(args, "-H", fmt.Sprintf("%s: %s", k, srv.Headers[k]))
	}
	for _, k := range envKeys {
		args = append(args, "-e", k+"="+srv.Env[k])
	}
	args = append(args, srv.Name)
	if srv.URL != "" {
		args = append(args, srv.URL)
		return args
	}
	if len(srv.Args) > 0 || strings.HasPrefix(srv.Command, "-") {
		args = append(args, "--")
	}
	args = append(args, srv.Command)
	args = append(args, srv.Args...)
	return args
}

func providerMCPConfigPath(providerName string) (string, string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve home directory: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "agy":
		return filepath.Join(home, ".gemini", "config", "mcp_config.json"), "json", nil
	case "claude":
		return filepath.Join(home, ".claude.json"), "json", nil
	case "codex":
		return filepath.Join(home, ".codex", "config.toml"), "toml", nil
	default:
		return "", "", fmt.Errorf("%s provider does not have an MCP config path", providerName)
	}
}

func writeMCPConfigFallback(providerName string, srv MCPServerConfig) (string, error) {
	path, format, err := providerMCPConfigPath(providerName)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create config dir: %w", err)
	}

	switch format {
	case "json":
		root := make(map[string]json.RawMessage)
		if existing, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(existing)) > 0 {
			if err := json.Unmarshal(existing, &root); err != nil {
				return "", fmt.Errorf("parse existing %s: %w", path, err)
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		if root == nil {
			root = make(map[string]json.RawMessage)
		}

		servers := make(map[string]json.RawMessage)
		if rawServers, ok := root["mcpServers"]; ok && len(bytes.TrimSpace(rawServers)) > 0 {
			if err := json.Unmarshal(rawServers, &servers); err != nil {
				return "", fmt.Errorf("parse mcpServers in %s: %w", path, err)
			}
		}
		if servers == nil {
			servers = make(map[string]json.RawMessage)
		}

		srvBytes, err := json.Marshal(srv)
		if err != nil {
			return "", err
		}
		servers[srv.Name] = json.RawMessage(srvBytes)

		serversBytes, err := json.Marshal(servers)
		if err != nil {
			return "", err
		}
		root["mcpServers"] = json.RawMessage(serversBytes)

		out, err := json.MarshalIndent(root, "", "  ")
		if err != nil {
			return "", err
		}
		out = append(out, '\n')
		if err := writeMCPFileAtomic(path, out, 0o600); err != nil {
			return "", err
		}
		return path, nil

	case "toml":
		root := make(map[string]any)
		if existing, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(existing)) > 0 {
			if _, err := toml.Decode(string(existing), &root); err != nil {
				return "", fmt.Errorf("parse existing %s: %w", path, err)
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		if root == nil {
			root = make(map[string]any)
		}

		servers, ok := root["mcp_servers"].(map[string]any)
		if !ok || servers == nil {
			servers = make(map[string]any)
		}

		entry := make(map[string]any)
		if srv.Command != "" {
			entry["command"] = srv.Command
		}
		if len(srv.Args) > 0 {
			entry["args"] = srv.Args
		}
		if srv.URL != "" {
			entry["url"] = srv.URL
		}
		if len(srv.Env) > 0 {
			entry["env"] = srv.Env
		}
		if len(srv.Headers) > 0 {
			entry["http_headers"] = srv.Headers
		}
		if srv.Disabled {
			entry["enabled"] = false
		}
		servers[srv.Name] = entry
		root["mcp_servers"] = servers

		var buf bytes.Buffer
		if err := toml.NewEncoder(&buf).Encode(root); err != nil {
			return "", fmt.Errorf("encode %s: %w", path, err)
		}
		if err := writeMCPFileAtomic(path, buf.Bytes(), 0o600); err != nil {
			return "", err
		}
		return path, nil

	default:
		return "", fmt.Errorf("unsupported config format %q", format)
	}
}

func writeMCPFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Chmod(mode); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func shouldFallbackMCPConfig(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrToSGuardrail) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	patterns := []string{
		"unknown flag",
		"unknown option",
		"unrecognized option",
		"unexpected argument",
		"unknown subcommand",
		"invalid subcommand",
		"unknown command",
		"unrecognized subcommand",
		"flag provided but not defined",
		"not supported",
		"unsupported",
	}
	for _, p := range patterns {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

type maskedError struct {
	msg string
	err error
}

func (e *maskedError) Error() string { return e.msg }
func (e *maskedError) Unwrap() error { return e.err }

func maskError(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	masked := MaskMCPText(err.Error(), secrets)
	if masked == err.Error() {
		return err
	}
	return &maskedError{msg: masked, err: err}
}

func mcpCLISupportsConfig(providerName string, srv MCPServerConfig) bool {
	if srv.Disabled {
		return false
	}
	if strings.EqualFold(providerName, "codex") {
		if srv.URL != "" && (len(srv.Headers) > 0 || len(srv.Env) > 0) {
			return false
		}
		if srv.URL == "" && len(srv.Headers) > 0 {
			return false
		}
	}
	return true
}

// AddMCPServerForProvider registers an MCP server using `<provider> mcp add`
// first, falling back to writing the provider's config file if the CLI does
// not support the requested flags/subcommand or cannot represent all fields.
func AddMCPServerForProvider(ctx context.Context, prov Provider, binary string, srv MCPServerConfig) (MCPAddResult, error) {
	if prov == nil {
		prov = &agyProvider{}
	}
	if !prov.Capabilities().MCP {
		return MCPAddResult{}, fmt.Errorf("%s provider does not support mcp subcommand", prov.Name())
	}
	if err := validateEnvSlice(os.Environ()); err != nil {
		return MCPAddResult{}, err
	}
	if err := validateMCPServerConfig(srv); err != nil {
		return MCPAddResult{}, err
	}

	if !mcpCLISupportsConfig(prov.Name(), srv) {
		cfgPath, cfgErr := writeMCPConfigFallback(prov.Name(), srv)
		if cfgErr != nil {
			return MCPAddResult{}, cfgErr
		}
		return MCPAddResult{
			Server:     srv.Name,
			Method:     "config",
			ConfigPath: cfgPath,
			Output:     fmt.Sprintf("saved %s to %s", FormatMCPServerSummary(srv), cfgPath),
		}, nil
	}

	secrets := extractServerSecrets(srv)
	cliArgs := buildMCPAddCLIArgs(prov.Name(), srv)
	out, err := prov.RunMCP(ctx, binary, cliArgs...)
	maskedOut := MaskMCPText(out, secrets)
	if err == nil {
		return MCPAddResult{
			Server: srv.Name,
			Method: "cli",
			Output: maskedOut,
		}, nil
	}
	if !shouldFallbackMCPConfig(err) {
		return MCPAddResult{}, maskError(err, secrets)
	}

	cfgPath, cfgErr := writeMCPConfigFallback(prov.Name(), srv)
	if cfgErr != nil {
		return MCPAddResult{}, fmt.Errorf("cli failed (%s) and config fallback failed: %w", MaskMCPText(err.Error(), secrets), cfgErr)
	}
	return MCPAddResult{
		Server:     srv.Name,
		Method:     "config",
		ConfigPath: cfgPath,
		Output:     fmt.Sprintf("saved %s to %s", FormatMCPServerSummary(srv), cfgPath),
	}, nil
}

// AddMCPServersForProvider registers one or more MCP servers sequentially.
func AddMCPServersForProvider(ctx context.Context, prov Provider, binary string, srvs []MCPServerConfig) ([]MCPAddResult, error) {
	if len(srvs) == 0 {
		return nil, errors.New("no MCP servers to add")
	}
	results := make([]MCPAddResult, 0, len(srvs))
	for _, srv := range srvs {
		res, err := AddMCPServerForProvider(ctx, prov, binary, srv)
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

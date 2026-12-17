package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestParseMCPAddArgs(t *testing.T) {
	t.Run("docker stdio with env before and after name", func(t *testing.T) {
		srv, err := ParseMCPAddArgs([]string{
			"-e", "JIRA_URL=https://aplikasi.atlassian.net",
			"--env=JIRA_API_TOKEN=tok=with=equals",
			"mcp-atlassian",
			"-e", "READ_ONLY_MODE=false",
			"--",
			"docker", "run", "-i", "--rm",
			"-e", "JIRA_URL",
			"-e", "JIRA_API_TOKEN",
			"ghcr.io/sooperset/mcp-atlassian:latest",
		})
		if err != nil {
			t.Fatalf("ParseMCPAddArgs: %v", err)
		}
		if srv.Name != "mcp-atlassian" || srv.Type != "stdio" || srv.Command != "docker" {
			t.Fatalf("unexpected server: %+v", srv)
		}
		wantArgs := []string{"run", "-i", "--rm", "-e", "JIRA_URL", "-e", "JIRA_API_TOKEN", "ghcr.io/sooperset/mcp-atlassian:latest"}
		if !slices.Equal(srv.Args, wantArgs) {
			t.Fatalf("Args = %v, want %v", srv.Args, wantArgs)
		}
		if srv.Env["JIRA_URL"] != "https://aplikasi.atlassian.net" ||
			srv.Env["JIRA_API_TOKEN"] != "tok=with=equals" ||
			srv.Env["READ_ONLY_MODE"] != "false" {
			t.Fatalf("unexpected Env: %+v", srv.Env)
		}
	})

	t.Run("stops flag parsing after command without double dash", func(t *testing.T) {
		srv, err := ParseMCPAddArgs([]string{
			"-e", "JIRA_API_TOKEN=secret123",
			"mcp-atlassian",
			"docker", "run", "-i", "--rm", "-e", "JIRA_URL", "ghcr.io/sooperset/mcp-atlassian:latest",
		})
		if err != nil {
			t.Fatalf("ParseMCPAddArgs: %v", err)
		}
		if len(srv.Env) != 1 || srv.Env["JIRA_API_TOKEN"] != "secret123" {
			t.Fatalf("expected only JIRA_API_TOKEN in Env, got %+v", srv.Env)
		}
		wantArgs := []string{"run", "-i", "--rm", "-e", "JIRA_URL", "ghcr.io/sooperset/mcp-atlassian:latest"}
		if !slices.Equal(srv.Args, wantArgs) {
			t.Fatalf("Args = %v, want %v", srv.Args, wantArgs)
		}
	})

	t.Run("http auto-detect with header", func(t *testing.T) {
		srv, err := ParseMCPAddArgs([]string{
			"-H", "Authorization: Bearer tok123",
			"docs",
			"https://example.com/mcp",
		})
		if err != nil {
			t.Fatalf("ParseMCPAddArgs: %v", err)
		}
		if srv.Type != "http" || srv.URL != "https://example.com/mcp" || srv.Command != "" {
			t.Fatalf("unexpected http server: %+v", srv)
		}
		if srv.Headers["Authorization"] != "Bearer tok123" {
			t.Fatalf("unexpected headers: %+v", srv.Headers)
		}
	})

	t.Run("errors and guardrail", func(t *testing.T) {
		if _, err := ParseMCPAddArgs([]string{"-e", "NO_EQUALS", "srv", "docker"}); err == nil {
			t.Fatal("expected error for env without '='")
		} else if strings.Contains(err.Error(), "NO_EQUALS") {
			t.Fatalf("malformed env error leaked raw value: %v", err)
		}
		if _, err := ParseMCPAddArgs([]string{"-e", "JIRA TOKEN=secret-leak-1", "srv", "docker"}); err == nil {
			t.Fatal("expected error for env key with space")
		} else if strings.Contains(err.Error(), "secret-leak-1") {
			t.Fatalf("malformed env key error leaked secret: %v", err)
		}
		if _, err := ParseMCPAddArgs([]string{"-H", "Authorization Bearer secret-leak-2", "srv", "https://example.com/mcp"}); err == nil {
			t.Fatal("expected error for header without colon")
		} else if strings.Contains(err.Error(), "secret-leak-2") {
			t.Fatalf("malformed header error leaked secret: %v", err)
		}
		if _, err := ParseMCPAddArgs([]string{"-H", ": secret-leak-3", "srv", "https://example.com/mcp"}); err == nil {
			t.Fatal("expected error for empty header key")
		} else if strings.Contains(err.Error(), "secret-leak-3") {
			t.Fatalf("empty header key error leaked secret: %v", err)
		}
		if _, err := ParseMCPAddArgs([]string{"only-name"}); err == nil {
			t.Fatal("expected error for missing command/url")
		}
		if _, err := ParseMCPAddArgs([]string{"-e", "NODE_TLS_REJECT_UNAUTHORIZED=0", "srv", "docker"}); !errors.Is(err, ErrToSGuardrail) {
			t.Fatalf("expected ErrToSGuardrail, got: %v", err)
		}
	})
}

func TestParseMCPJSON(t *testing.T) {
	t.Run("atlassian mcpServers format with code fence", func(t *testing.T) {
		raw := "```json\n" + `{
  "mcpServers": {
    "mcp-atlassian": {
      "command": "docker",
      "args": [
        "run", "-i", "--rm",
        "-e", "JIRA_URL",
        "-e", "JIRA_API_TOKEN",
        "ghcr.io/sooperset/mcp-atlassian:latest"
      ],
      "env": {
        "JIRA_URL": "https://aplikasi.atlassian.net",
        "JIRA_API_TOKEN": "token-jira-123",
        "READ_ONLY_MODE": "false"
      }
    }
  }
}` + "\n```"
		srvs, err := ParseMCPJSON(raw)
		if err != nil {
			t.Fatalf("ParseMCPJSON: %v", err)
		}
		if len(srvs) != 1 {
			t.Fatalf("len = %d, want 1", len(srvs))
		}
		s := srvs[0]
		if s.Name != "mcp-atlassian" || s.Command != "docker" || s.Type != "stdio" {
			t.Fatalf("unexpected server: %+v", s)
		}
		if s.Env["JIRA_API_TOKEN"] != "token-jira-123" || s.Env["READ_ONLY_MODE"] != "false" {
			t.Fatalf("unexpected env: %+v", s.Env)
		}
	})

	t.Run("name plus single object and serverUrl alias", func(t *testing.T) {
		srvs, err := ParseMCPJSON(`docs {"serverUrl":"https://example.com/mcp","headers":{"X-Api-Key":"k1"}}`)
		if err != nil {
			t.Fatalf("ParseMCPJSON: %v", err)
		}
		if len(srvs) != 1 || srvs[0].Name != "docs" || srvs[0].URL != "https://example.com/mcp" || srvs[0].Type != "http" {
			t.Fatalf("unexpected server: %+v", srvs)
		}
	})

	t.Run("direct map without mcpServers wrapper", func(t *testing.T) {
		srvs, err := ParseMCPJSON(`{"b":{"url":"https://b.test/mcp"},"a":{"command":"npx","args":["-y","pkg"]}}`)
		if err != nil {
			t.Fatalf("ParseMCPJSON: %v", err)
		}
		if len(srvs) != 2 || srvs[0].Name != "a" || srvs[1].Name != "b" {
			t.Fatalf("expected sorted [a, b], got %+v", srvs)
		}
	})

	t.Run("invalid payloads", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"{}",
			`{"mcpServers":{}}`,
			`{"mcpServers":{"bad":{}}}`,
			`not-json`,
		} {
			if _, err := ParseMCPJSON(bad); err == nil {
				t.Errorf("expected error for %q", bad)
			}
		}
	})
}

func TestBuildMCPAddCLIArgsProviders(t *testing.T) {
	stdioSrv := MCPServerConfig{
		Name:    "mcp-atlassian",
		Type:    "stdio",
		Command: "docker",
		Args:    []string{"run", "-i", "--rm", "img"},
		Env:     map[string]string{"B": "2", "A": "1"},
	}
	httpSrv := MCPServerConfig{
		Name:    "docs",
		Type:    "http",
		URL:     "https://example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer tok"},
	}

	agyArgs := buildMCPAddCLIArgs("agy", stdioSrv)
	wantAgy := []string{"add", "-t", "stdio", "-e", "A=1", "-e", "B=2", "mcp-atlassian", "--", "docker", "run", "-i", "--rm", "img"}
	if !slices.Equal(agyArgs, wantAgy) {
		t.Fatalf("agy stdio args = %v, want %v", agyArgs, wantAgy)
	}

	claudeArgs := buildMCPAddCLIArgs("claude", httpSrv)
	wantClaude := []string{"add", "-t", "http", "-H", "Authorization: Bearer tok", "docs", "https://example.com/mcp"}
	if !slices.Equal(claudeArgs, wantClaude) {
		t.Fatalf("claude http args = %v, want %v", claudeArgs, wantClaude)
	}

	codexStdio := buildMCPAddCLIArgs("codex", stdioSrv)
	wantCodexStdio := []string{"add", "mcp-atlassian", "--env", "A=1", "--env", "B=2", "--", "docker", "run", "-i", "--rm", "img"}
	if !slices.Equal(codexStdio, wantCodexStdio) {
		t.Fatalf("codex stdio args = %v, want %v", codexStdio, wantCodexStdio)
	}

	codexHTTP := buildMCPAddCLIArgs("codex", httpSrv)
	wantCodexHTTP := []string{"add", "docs", "--url", "https://example.com/mcp"}
	if !slices.Equal(codexHTTP, wantCodexHTTP) {
		t.Fatalf("codex http args = %v, want %v", codexHTTP, wantCodexHTTP)
	}
}

func TestAddMCPServerCLIAndFallback(t *testing.T) {
	srv := MCPServerConfig{
		Name:    "mcp-atlassian",
		Type:    "stdio",
		Command: "docker",
		Args:    []string{"run", "-i", "--rm", "-e", "JIRA_API_TOKEN", "ghcr.io/sooperset/mcp-atlassian:latest"},
		Env:     map[string]string{"JIRA_API_TOKEN": "tok-secret-123"},
	}

	t.Run("CLI success records argv", func(t *testing.T) {
		dir := t.TempDir()
		logFile := filepath.Join(dir, "argv.txt")
		bin := filepath.Join(dir, "agy")
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + logFile + "\necho 'added'\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		res, err := AddMCPServerForProvider(context.Background(), &agyProvider{}, bin, srv)
		if err != nil {
			t.Fatalf("AddMCPServerForProvider: %v", err)
		}
		if res.Method != "cli" {
			t.Fatalf("Method = %q, want cli", res.Method)
		}
		raw, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSpace(string(raw)), "\n")
		want := append([]string{"mcp"}, buildMCPAddCLIArgs("agy", srv)...)
		if !slices.Equal(got, want) {
			t.Fatalf("CLI argv = %v, want %v", got, want)
		}
	})

	t.Run("CLI unknown flag falls back to config for agy claude codex preserving existing", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)

		// Seed existing files for all 3 providers.
		agyCfg := filepath.Join(home, ".gemini", "config", "mcp_config.json")
		if err := os.MkdirAll(filepath.Dir(agyCfg), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(agyCfg, []byte(`{"otherKey":true,"mcpServers":{"existing":{"command":"node"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		claudeCfg := filepath.Join(home, ".claude.json")
		if err := os.WriteFile(claudeCfg, []byte(`{"theme":"dark","mcpServers":{"existing":{"command":"node"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		codexCfg := filepath.Join(home, ".codex", "config.toml")
		if err := os.MkdirAll(filepath.Dir(codexCfg), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(codexCfg, []byte("model = \"gpt-5.4\"\n\n[mcp_servers.existing]\ncommand = \"node\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		binDir := t.TempDir()
		providers := []struct {
			prov    Provider
			binName string
			cfgPath string
			format  string
		}{
			{&agyProvider{}, "agy", agyCfg, "json"},
			{&claudeProvider{}, "claude", claudeCfg, "json"},
			{&codexProvider{}, "codex", codexCfg, "toml"},
		}
		for _, tc := range providers {
			bin := filepath.Join(binDir, tc.binName)
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'error: unknown flag: --env' >&2\nexit 2\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			res, err := AddMCPServerForProvider(context.Background(), tc.prov, bin, srv)
			if err != nil {
				t.Fatalf("%s fallback failed: %v", tc.binName, err)
			}
			if res.Method != "config" || res.ConfigPath != tc.cfgPath {
				t.Fatalf("%s result = %+v, want config at %s", tc.binName, res, tc.cfgPath)
			}
			info, err := os.Stat(tc.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Fatalf("%s perm = %o, want 0600", tc.cfgPath, perm)
			}
			data, err := os.ReadFile(tc.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if tc.format == "json" {
				var root map[string]any
				if err := json.Unmarshal(data, &root); err != nil {
					t.Fatal(err)
				}
				servers := root["mcpServers"].(map[string]any)
				if _, ok := servers["existing"]; !ok {
					t.Fatalf("%s lost existing server", tc.binName)
				}
				added := servers["mcp-atlassian"].(map[string]any)
				if added["command"] != "docker" {
					t.Fatalf("%s added command = %v", tc.binName, added["command"])
				}
			} else {
				var root map[string]any
				if _, err := toml.Decode(string(data), &root); err != nil {
					t.Fatal(err)
				}
				if root["model"] != "gpt-5.4" {
					t.Fatalf("codex lost existing top-level model key: %+v", root)
				}
				servers := root["mcp_servers"].(map[string]any)
				if _, ok := servers["existing"]; !ok {
					t.Fatal("codex lost existing server")
				}
				added := servers["mcp-atlassian"].(map[string]any)
				if added["command"] != "docker" {
					t.Fatalf("codex added command = %v", added["command"])
				}
			}
		}
	})

	t.Run("codex HTTP with headers skips CLI and writes config.toml", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		binDir := t.TempDir()
		marker := filepath.Join(binDir, "cli-called")
		codexBin := filepath.Join(binDir, "codex")
		if err := os.WriteFile(codexBin, []byte("#!/bin/sh\ntouch "+marker+"\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		httpWithHdr := MCPServerConfig{
			Name:    "docs",
			Type:    "http",
			URL:     "https://example.com/mcp",
			Headers: map[string]string{"Authorization": "Bearer secret-codex-tok"},
		}
		res, err := AddMCPServerForProvider(context.Background(), &codexProvider{}, codexBin, httpWithHdr)
		if err != nil {
			t.Fatalf("codex http+headers failed: %v", err)
		}
		if res.Method != "config" {
			t.Fatalf("Method = %q, want config", res.Method)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("expected codex CLI to be skipped when HTTP server has headers")
		}
		codexCfg := filepath.Join(home, ".codex", "config.toml")
		data, err := os.ReadFile(codexCfg)
		if err != nil {
			t.Fatal(err)
		}
		var root map[string]any
		if _, err := toml.Decode(string(data), &root); err != nil {
			t.Fatal(err)
		}
		servers := root["mcp_servers"].(map[string]any)
		added := servers["docs"].(map[string]any)
		if added["url"] != "https://example.com/mcp" {
			t.Fatalf("url = %v", added["url"])
		}
		hdrs := added["http_headers"].(map[string]any)
		if hdrs["Authorization"] != "Bearer secret-codex-tok" {
			t.Fatalf("http_headers = %+v", hdrs)
		}
	})

	t.Run("disabled server skips CLI and writes config directly", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		binDir := t.TempDir()
		marker := filepath.Join(binDir, "cli-called")
		agyBin := filepath.Join(binDir, "agy")
		if err := os.WriteFile(agyBin, []byte("#!/bin/sh\ntouch "+marker+"\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		disabledSrv := srv
		disabledSrv.Disabled = true
		res, err := AddMCPServerForProvider(context.Background(), &agyProvider{}, agyBin, disabledSrv)
		if err != nil {
			t.Fatalf("disabled server failed: %v", err)
		}
		if res.Method != "config" {
			t.Fatalf("Method = %q, want config", res.Method)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("expected CLI to be skipped for disabled server")
		}
	})

	t.Run("config fallback handles null mcpServers and null root without panic", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			content string
			wantKey string
		}{
			{"null mcpServers", `{"otherKey": true, "mcpServers": null}`, "otherKey"},
			{"null root", `null`, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				agyCfg := filepath.Join(home, ".gemini", "config", "mcp_config.json")
				if err := os.MkdirAll(filepath.Dir(agyCfg), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(agyCfg, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := writeMCPConfigFallback("agy", srv); err != nil {
					t.Fatalf("writeMCPConfigFallback: %v", err)
				}
				data, err := os.ReadFile(agyCfg)
				if err != nil {
					t.Fatal(err)
				}
				var root map[string]any
				if err := json.Unmarshal(data, &root); err != nil {
					t.Fatal(err)
				}
				if tc.wantKey != "" {
					if _, ok := root[tc.wantKey]; !ok {
						t.Fatalf("lost %q in %+v", tc.wantKey, root)
					}
				}
				servers := root["mcpServers"].(map[string]any)
				if _, ok := servers["mcp-atlassian"]; !ok {
					t.Fatalf("missing added server in %+v", servers)
				}
			})
		}
	})

	t.Run("preserves sentinel errors ErrToSGuardrail and context.Canceled", func(t *testing.T) {
		dir := t.TempDir()
		badBin := filepath.Join(dir, "unofficial-cli")
		if err := os.WriteFile(badBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := AddMCPServerForProvider(context.Background(), &agyProvider{}, badBin, srv); !errors.Is(err, ErrToSGuardrail) {
			t.Fatalf("expected ErrToSGuardrail, got: %v", err)
		}

		agyBin := filepath.Join(dir, "agy")
		if err := os.WriteFile(agyBin, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := AddMCPServerForProvider(ctx, &agyProvider{}, agyBin, srv); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
	})

	t.Run("gemini unsupported", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		if _, err := AddMCPServerForProvider(context.Background(), &geminiProvider{}, "", srv); err == nil {
			t.Fatal("expected error for gemini provider")
		}
	})
}

func TestMaskMCPTextAndJSONNoOvermask(t *testing.T) {
	// Trivial literals like "false" or "1" must not corrupt unrelated text.
	got := MaskMCPText(`exit status 1: "disabled": false, token=super-secret-123`, []string{"false", "1", "0", "super-secret-123"})
	want := `exit status 1: "disabled": false, token=***`
	if got != want {
		t.Fatalf("MaskMCPText = %q, want %q", got, want)
	}

	// Structural JSON masking preserves "disabled":false while masking env/headers.
	raw := `{"mcpServers":{"mcp-atlassian":{"command":"docker","disabled":false,"env":{"JIRA_API_TOKEN":"tok-999","READ_ONLY_MODE":"false"},"headers":{"Authorization":"Bearer hdr-999"}}}}`
	masked, err := MaskMCPJSON(raw)
	if err != nil {
		t.Fatalf("MaskMCPJSON: %v", err)
	}
	if strings.Contains(masked, "tok-999") || strings.Contains(masked, "hdr-999") {
		t.Fatalf("secret leaked in MaskMCPJSON: %s", masked)
	}
	if !strings.Contains(masked, `"disabled":false`) {
		t.Fatalf("MaskMCPJSON corrupted disabled boolean: %s", masked)
	}
	if !strings.Contains(masked, `"READ_ONLY_MODE":"***"`) || !strings.Contains(masked, `"JIRA_API_TOKEN":"***"`) {
		t.Fatalf("expected masked env values in %s", masked)
	}
}

func TestMaskMCPArgsAndText(t *testing.T) {
	secret := "super-secret-123"
	args := []string{"add", "-e", "JIRA_API_TOKEN=" + secret, "mcp-atlassian", "--", "docker", "run", "-e", "JIRA_API_TOKEN"}
	masked := MaskMCPArgs(args)
	joined := strings.Join(masked, " ")
	if strings.Contains(joined, secret) {
		t.Fatalf("secret leaked in MaskMCPArgs: %s", joined)
	}
	if !strings.Contains(joined, "JIRA_API_TOKEN=***") {
		t.Fatalf("expected JIRA_API_TOKEN=*** in %s", joined)
	}
	if !strings.HasSuffix(joined, "docker run -e JIRA_API_TOKEN") {
		t.Fatalf("pass-through docker args altered: %s", joined)
	}

	summary := FormatMCPServerSummary(MCPServerConfig{
		Name:    "mcp-atlassian",
		Type:    "stdio",
		Command: "docker",
		Env:     map[string]string{"JIRA_API_TOKEN": secret},
	})
	if strings.Contains(summary, secret) || !strings.Contains(summary, "JIRA_API_TOKEN=***") {
		t.Fatalf("unexpected summary: %s", summary)
	}

	// runSubcommandMCP error path must mask echoed secret.
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"bad value: "+secret+"\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := RunMCP(context.Background(), bin, "add", "-e", "JIRA_API_TOKEN="+secret, "mcp-atlassian", "docker")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(out, secret) || strings.Contains(err.Error(), secret) {
		t.Fatalf("secret leaked in RunMCP error/output: out=%q err=%v", out, err)
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatalf("expected *** in masked error, got: %v", err)
	}
}

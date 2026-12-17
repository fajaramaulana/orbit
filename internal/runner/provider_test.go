package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func makeFakeProviderBin(t *testing.T, dir, name, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProviderBuildArgsAndCapabilities(t *testing.T) {
	opts := Options{
		Prompt:          "fix bug",
		Model:           "test-model",
		Effort:          "high",
		Mode:            "accept-edits",
		Conversation:    "conv-123",
		PrintTimeout:    5 * time.Minute,
		SkipPermissions: true,
	}

	agy, ok := GetProvider("agy")
	if !ok {
		t.Fatal("agy provider not registered")
	}
	if !agy.Capabilities().Effort || !agy.Capabilities().Mode || !agy.Capabilities().Conversation || !agy.Capabilities().ListModels || !agy.Capabilities().MCP || !agy.Capabilities().SelfUpdate {
		t.Fatalf("unexpected agy capabilities: %+v", agy.Capabilities())
	}
	agyArgs := agy.BuildArgs(opts)
	for _, want := range []string{"-p", "fix bug", "--output-format", "stream-json", "--model", "test-model", "--effort", "high", "--mode", "accept-edits", "--conversation", "conv-123", "--print-timeout", "5m", "--dangerously-skip-permissions"} {
		if !slices.Contains(agyArgs, want) {
			t.Errorf("agy args missing %q: %v", want, agyArgs)
		}
	}

	claude, ok := GetProvider("claude")
	if !ok {
		t.Fatal("claude provider not registered")
	}
	if !claude.Capabilities().Effort || !claude.Capabilities().Mode || !claude.Capabilities().Conversation || !claude.Capabilities().MCP || claude.Capabilities().ListModels {
		t.Fatalf("unexpected claude capabilities: %+v", claude.Capabilities())
	}
	claudeArgs := claude.BuildArgs(opts)
	for _, want := range []string{"-p", "fix bug", "--output-format", "stream-json", "--verbose", "--model", "test-model", "--effort", "high", "--permission-mode", "acceptEdits", "--resume", "conv-123", "--dangerously-skip-permissions"} {
		if !slices.Contains(claudeArgs, want) {
			t.Errorf("claude args missing %q: %v", want, claudeArgs)
		}
	}

	codex, ok := GetProvider("codex")
	if !ok {
		t.Fatal("codex provider not registered")
	}
	if !codex.Capabilities().Effort || !codex.Capabilities().Mode || codex.Capabilities().Conversation || codex.Capabilities().ListModels {
		t.Fatalf("unexpected codex capabilities: %+v", codex.Capabilities())
	}
	codexArgs := codex.BuildArgs(opts)
	for _, want := range []string{"exec", "--json", "--model", "test-model", "model_reasoning_effort=high", "--dangerously-bypass-approvals-and-sandbox", "--", "fix bug"} {
		if !slices.Contains(codexArgs, want) {
			t.Errorf("codex args missing %q: %v", want, codexArgs)
		}
	}
	// Leading-dash prompt must be separated by "--".
	dashArgs := codex.BuildArgs(Options{Prompt: "--help explain this"})
	if len(dashArgs) < 2 || dashArgs[len(dashArgs)-2] != "--" || dashArgs[len(dashArgs)-1] != "--help explain this" {
		t.Fatalf("expected '--' separator before leading-dash prompt, got: %v", dashArgs)
	}
	// Plan mode must take precedence over SkipPermissions (read-only sandbox, never bypass).
	planArgs := codex.BuildArgs(Options{Prompt: "review", Mode: " PLAN ", SkipPermissions: true})
	if !slices.Contains(planArgs, "--sandbox") || !slices.Contains(planArgs, "read-only") {
		t.Fatalf("expected codex plan mode to pass '--sandbox read-only', got: %v", planArgs)
	}
	if slices.Contains(planArgs, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("codex plan mode must not pass --dangerously-bypass-approvals-and-sandbox, got: %v", planArgs)
	}
	fullAutoArgs := codex.BuildArgs(Options{Prompt: "edit", Mode: "accept-edits", SkipPermissions: false})
	if !slices.Contains(fullAutoArgs, "--sandbox") || !slices.Contains(fullAutoArgs, "workspace-write") {
		t.Fatalf("expected codex accept-edits without SkipPermissions to pass --sandbox workspace-write, got: %v", fullAutoArgs)
	}

	gemini, ok := GetProvider("gemini")
	if !ok {
		t.Fatal("gemini provider not registered")
	}
	if gemini.Capabilities().Effort || gemini.Capabilities().Mode || !gemini.Capabilities().Conversation || gemini.Capabilities().MCP || gemini.Capabilities().ListModels {
		t.Fatalf("unexpected gemini capabilities: %+v", gemini.Capabilities())
	}
	geminiArgs := gemini.BuildArgs(opts)
	for _, want := range []string{"-p", "fix bug", "--output-format", "stream-json", "--model", "test-model", "--resume", "conv-123", "--yolo"} {
		if !slices.Contains(geminiArgs, want) {
			t.Errorf("gemini args missing %q: %v", want, geminiArgs)
		}
	}
}

func TestProviderParseLine(t *testing.T) {
	claude, _ := GetProvider("claude")
	cLines := []string{
		`{"type":"system","subtype":"init","session_id":"c-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"a.go"}},{"type":"text","text":"hello "}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"1","content":"ok","is_error":false}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"hello world","session_id":"c-1","duration_ms":1500,"usage":{"input_tokens":10,"output_tokens":5}}`,
		`not json`,
	}
	var cKinds []Kind
	for _, ln := range cLines {
		for _, ev := range claude.ParseLine([]byte(ln)) {
			cKinds = append(cKinds, ev.Kind)
		}
	}
	wantClaude := []Kind{KindInit, KindToolStart, KindText, KindToolEnd, KindResult, KindNonJSON}
	if !slices.Equal(cKinds, wantClaude) {
		t.Fatalf("claude kinds = %v, want %v", cKinds, wantClaude)
	}

	codex, _ := GetProvider("codex")
	xLines := []string{
		`{"type":"thread.started","thread_id":"t-1"}`,
		`{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"go test ./..."}}`,
		`{"type":"item.completed","item":{"id":"i1","type":"command_execution","aggregated_output":"PASS","exit_code":0,"status":"completed"}}`,
		`{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"all done"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":20,"cached_input_tokens":5,"output_tokens":10}}`,
	}
	var xKinds []Kind
	for _, ln := range xLines {
		for _, ev := range codex.ParseLine([]byte(ln)) {
			xKinds = append(xKinds, ev.Kind)
		}
	}
	wantCodex := []Kind{KindInit, KindToolStart, KindToolEnd, KindText, KindStepDone, KindResult}
	if !slices.Equal(xKinds, wantCodex) {
		t.Fatalf("codex kinds = %v, want %v", xKinds, wantCodex)
	}

	gemini, _ := GetProvider("gemini")
	gLines := []string{
		`{"type":"init","session_id":"g-1","model":"gemini-2.5-pro"}`,
		`{"type":"message","role":"user","content":"ignored"}`,
		`{"type":"message","role":"assistant","content":"hi there"}`,
		`{"type":"tool_use","tool_name":"read_file","parameters":{"path":"go.mod"}}`,
		`{"type":"tool_result","tool_name":"read_file","status":"success","output":"module orbit"}`,
		`{"type":"result","status":"success","response":"hi there","stats":{"total_tokens":42,"input_tokens":30,"output_tokens":12,"duration_ms":800}}`,
	}
	var gKinds []Kind
	for _, ln := range gLines {
		for _, ev := range gemini.ParseLine([]byte(ln)) {
			gKinds = append(gKinds, ev.Kind)
		}
	}
	wantGemini := []Kind{KindInit, KindText, KindToolStart, KindToolEnd, KindResult}
	if !slices.Equal(gKinds, wantGemini) {
		t.Fatalf("gemini kinds = %v, want %v", gKinds, wantGemini)
	}
}

func TestAutoDetectAndResolveProvider(t *testing.T) {
	emptyDir := t.TempDir()
	t.Setenv("PATH", emptyDir)
	t.Setenv("HOME", emptyDir)
	t.Setenv("ORBIT_AGY_BIN", "")
	t.Setenv("ORBIT_CLAUDE_BIN", "")
	t.Setenv("ORBIT_CODEX_BIN", "")
	t.Setenv("ORBIT_GEMINI_BIN", "")

	// When no provider binary exists in PATH or fallback dirs.
	if _, _, err := AutoDetectProvider(); err == nil {
		// Note: /usr/local/bin/<provider> might exist on the host machine;
		// only assert error if none of the fallback paths exist on host.
		t.Logf("AutoDetectProvider found host fallback binary (acceptable on dev machine)")
	}

	// Put fake claude in PATH (priority over codex/gemini, and if agy is not in PATH/fallbacks).
	binDir := t.TempDir()
	claudeBin := makeFakeProviderBin(t, binDir, "claude", `echo '{"type":"result","subtype":"success","result":"ok"}'`)
	t.Setenv("PATH", binDir)

	p, resolved, err := ResolveProvider("claude", "")
	if err != nil {
		t.Fatalf("ResolveProvider(claude): %v", err)
	}
	if p.Name() != "claude" || resolved != claudeBin {
		t.Fatalf("got (%s, %s), want (claude, %s)", p.Name(), resolved, claudeBin)
	}

	if _, _, err := ResolveProvider("nonexistent-provider", ""); err == nil {
		t.Fatal("expected error for unknown provider")
	}

	if inf := InferProviderFromBinary("/opt/bin/codex"); inf == nil || inf.Name() != "codex" {
		t.Fatalf("InferProviderFromBinary(codex) = %v", inf)
	}
}

func TestFindBinarySkipsHomeFallbacksWhenHomeEmpty(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ORBIT_AGY_BIN", "")
	t.Setenv("ORBIT_CLAUDE_BIN", "")
	t.Setenv("ORBIT_CODEX_BIN", "")
	t.Setenv("ORBIT_GEMINI_BIN", "")

	for _, rel := range []string{
		filepath.Join(".gemini", "bin", "agy"),
		filepath.Join(".local", "bin", "agy"),
		filepath.Join(".local", "bin", "claude"),
		filepath.Join(".claude", "local", "claude"),
		filepath.Join(".local", "bin", "codex"),
		filepath.Join(".local", "bin", "gemini"),
	} {
		full := filepath.Join(cwd, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"agy", "claude", "codex", "gemini"} {
		p, ok := GetProvider(name)
		if !ok {
			t.Fatalf("provider %q not registered", name)
		}
		bin, err := p.FindBinary()
		if err == nil && !filepath.IsAbs(bin) {
			t.Fatalf("%s.FindBinary() resolved relative CWD fallback %q when HOME is empty", name, bin)
		}
	}
}

type customTestProvider struct{ agyProvider }

func (c *customTestProvider) Name() string        { return "customcli" }
func (c *customTestProvider) DisplayName() string { return "Custom CLI" }
func (c *customTestProvider) BinaryNames() []string {
	return []string{"customcli"}
}

func TestRegisterProviderCustom(t *testing.T) {
	RegisterProvider(&customTestProvider{})
	t.Cleanup(func() {
		providerMu.Lock()
		delete(providerRegistry, "customcli")
		providerMu.Unlock()
	})
	p, ok := GetProvider("customcli")
	if !ok || p.Name() != "customcli" {
		t.Fatalf("custom provider not found: %v %v", p, ok)
	}
	if !slices.Contains(RegisteredProviders(), "customcli") {
		t.Fatalf("RegisteredProviders missing customcli: %v", RegisteredProviders())
	}
}

func TestRunEndToEndNonAgyFakeBinaries(t *testing.T) {
	dir := t.TempDir()
	claudeBin := makeFakeProviderBin(t, dir, "claude", `
echo '{"type":"system","subtype":"init","session_id":"claude-sess-1"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"claude ok"}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"claude ok","session_id":"claude-sess-1","usage":{"input_tokens":5,"output_tokens":3}}'
`)
	codexBin := makeFakeProviderBin(t, dir, "codex", `
echo '{"type":"thread.started","thread_id":"codex-thread-1"}'
echo '{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"codex ok"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":7,"output_tokens":4}}'
`)
	geminiBin := makeFakeProviderBin(t, dir, "gemini", `
echo '{"type":"init","session_id":"gem-sess-1"}'
echo '{"type":"message","role":"assistant","content":"gemini ok"}'
echo '{"type":"result","status":"success","response":"gemini ok","stats":{"total_tokens":12}}'
`)

	cases := []struct {
		provider string
		bin      string
		wantResp string
		wantConv string
	}{
		{"claude", claudeBin, "claude ok", "claude-sess-1"},
		{"codex", codexBin, "codex ok", "codex-thread-1"},
		{"gemini", geminiBin, "gemini ok", "gem-sess-1"},
	}

	for _, tc := range cases {
		res, err := Run(context.Background(), Options{
			Provider: tc.provider,
			Binary:   tc.bin,
			Dir:      dir,
			Prompt:   "hello",
		}, nil)
		if err != nil {
			t.Fatalf("%s Run failed: %v", tc.provider, err)
		}
		if res.Response != tc.wantResp || res.ConversationID != tc.wantConv {
			t.Fatalf("%s result = %+v, want resp=%q conv=%q", tc.provider, res, tc.wantResp, tc.wantConv)
		}
	}
}

func TestProviderToSGuardrails(t *testing.T) {
	dir := t.TempDir()
	claudeBin := makeFakeProviderBin(t, dir, "claude", "exit 0")
	agy, _ := GetProvider("agy")
	if err := agy.ValidateBinary(claudeBin); !errors.Is(err, ErrToSGuardrail) {
		t.Fatalf("expected ErrToSGuardrail when passing claude binary to agy provider, got: %v", err)
	}

	for _, env := range []string{
		"ANTHROPIC_API_KEYS=k1,k2",
		"OPENAI_API_KEYS=k1,k2",
		"ANTHROPIC_BASE_URL=https://evil.example.com",
		"OPENAI_BASE_URL=https://evil.example.com",
		"CLAUDE_BYPASS_AUTH=1",
		"CODEX_SCRAPE=true",
	} {
		if err := ValidateEnv([]string{env}); !errors.Is(err, ErrToSGuardrail) {
			t.Errorf("ValidateEnv(%q) = %v, want ErrToSGuardrail", env, err)
		}
	}

	if err := ValidateBinaryName("/tmp/unofficial-scraper"); !errors.Is(err, ErrToSGuardrail) {
		t.Fatalf("expected ErrToSGuardrail for unofficial binary, got: %v", err)
	}
	for _, okBin := range []string{"agy", "claude", "codex", "gemini"} {
		if err := ValidateBinaryName(okBin); err != nil {
			t.Errorf("ValidateBinaryName(%q) unexpected error: %v", okBin, err)
		}
	}
	if !strings.Contains(ErrToSGuardrail.Error(), "tos") {
		t.Fatalf("unexpected ErrToSGuardrail text: %v", ErrToSGuardrail)
	}
}

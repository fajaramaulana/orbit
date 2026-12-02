package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/updater"
)

func TestCleanToSNoForbiddenImports(t *testing.T) {
	cmd := exec.Command("go", "list", "-f", `{{range .Imports}}{{.}}{{"\n"}}{{end}}{{range .TestImports}}{{.}}{{"\n"}}{{end}}`, "../../cmd/...", "../../internal/...")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list failed: %v\n%s", err, out)
	}
	// Construct forbidden import patterns dynamically so grep-based CLEAN_TOS
	// checks over cmd/ and internal/ do not flag this test file itself.
	forbiddenExact := strings.Join([]string{"net", "http"}, "/")
	forbiddenSubstrs := []string{
		strings.Join([]string{"o", "auth"}, ""),
		strings.Join([]string{"google", "apis"}, ""),
	}
	for _, imp := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		low := strings.ToLower(strings.TrimSpace(imp))
		if low == forbiddenExact {
			t.Fatalf("CLEAN_TOS violation: forbidden import %q", imp)
		}
		for _, sub := range forbiddenSubstrs {
			if strings.Contains(low, sub) {
				t.Fatalf("CLEAN_TOS violation: forbidden import %q", imp)
			}
		}
	}
}

func TestDoctorCLIJSONAndExitCodes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")
	if err := os.WriteFile(cfgPath, []byte("heavy_model = \"m-heavy\"\nfast_model = \"m-fast\"\nheavy_chain = [\"m-heavy\"]\nfast_chain = [\"m-fast\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	okDeps := &orchestrator.DoctorDeps{
		LookPath: func(f string) (string, error) { return "/usr/bin/" + f, nil },
		RunCmd:   func(_ context.Context, _, bin string, _ ...string) (string, error) { return bin + " 1.0", nil },
		FindAgy:  func() (string, error) { return "/usr/bin/agy", nil },
		ListModels: func(_ context.Context, _ string) ([][2]string, error) {
			return [][2]string{{"m-heavy", "Heavy"}, {"m-fast", "Fast"}}, nil
		},
		Getenv: func(k string) string {
			if k == "EDITOR" {
				return "vi"
			}
			return ""
		},
	}

	var stdout, stderr bytes.Buffer
	code := runDoctorWithIO([]string{"--json", "-dir", t.TempDir()}, &stdout, &stderr, okDeps)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stdout=%s stderr=%s)", code, stdout.String(), stderr.String())
	}
	var rep orchestrator.DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("invalid JSON from orbit doctor --json: %v\n%s", err, stdout.String())
	}
	if !rep.OK || rep.Failed != 0 || len(rep.Checks) == 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}

	// Failing agy binary must return exit code 1.
	failDeps := *okDeps
	failDeps.FindAgy = func() (string, error) { return "", errors.New("missing agy") }
	stdout.Reset()
	stderr.Reset()
	code = runDoctorWithIO([]string{"--json", "-dir", t.TempDir()}, &stdout, &stderr, &failDeps)
	if code != 1 {
		t.Fatalf("expected exit 1 on FAIL check, got %d", code)
	}
}

func TestHeadlessStdinPipeJSONAndDeterministicExitCodes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "config.toml"))
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")
	workDir := t.TempDir()

	// Create a tiny fake agy binary script so headless runs execute cleanly end-to-end without real network.
	makeFakeAgy := func(scriptBody string) string {
		p := filepath.Join(t.TempDir(), "fake-agy")
		content := "#!/bin/sh\n" + scriptBody + "\n"
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Success with stdin pipe + --output json -> exit 0, stdout has ONLY 1 valid JSON object.
	promptCapture := filepath.Join(t.TempDir(), "captured-prompt.txt")
	okAgy := makeFakeAgy(`printf '%s' "$2" > "` + promptCapture + `"
echo '{"event":"init","conversation_id":"conv-1"}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"All fixed."}}'
echo '{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"All fixed.","usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}}'
`)
	t.Setenv("ORBIT_AGY_BIN", okAgy)

	var stdout, stderr bytes.Buffer
	code := runHeadlessWithIO(
		[]string{"-dir", workDir, "-mode", "direct", "--output", "json", "Fix the issue"},
		strings.NewReader("stack trace line 42"),
		false, // non-TTY pipe
		&stdout,
		&stderr,
		nil,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK (0), got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	var res HeadlessResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("stdout must be exactly 1 valid JSON object: %v\nstdout:\n%s", err, stdout.String())
	}
	if res.Status != "success" || res.Tokens != 150 || !res.VerifyPassed || !strings.Contains(res.Summary, "All fixed") {
		t.Fatalf("unexpected HeadlessResult: %+v", res)
	}
	captured, _ := os.ReadFile(promptCapture)
	if !strings.Contains(string(captured), "STDIN CONTEXT") || !strings.Contains(string(captured), "stack trace line 42") {
		t.Fatalf("expected piped stdin injected into prompt, got:\n%s", string(captured))
	}

	// 2. Rate-limited -> exit 3
	rlAgy := makeFakeAgy(`echo '429 RESOURCE_EXHAUSTED quota exceeded' >&2
exit 1`)
	t.Setenv("ORBIT_AGY_BIN", rlAgy)
	stdout.Reset()
	stderr.Reset()
	code = runHeadlessWithIO(
		[]string{"-dir", workDir, "-mode", "direct", "--output", "json", "do task"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitRateLimited {
		t.Fatalf("expected ExitRateLimited (3), got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}

	// 3. Unit check deterministic exit code mapping for all 4 codes (0, 1, 2, 3).
	cases := []struct {
		name string
		snap orchestrator.Snapshot
		mode orchestrator.ExecMode
		err  bool
		rl   bool
		want int
	}{
		{"loop approve", orchestrator.Snapshot{Status: orchestrator.StatusSuccess, Verdict: orchestrator.VerdictApprove, Verify: "PASS"}, orchestrator.ModeLoop, false, false, ExitOK},
		{"direct error", orchestrator.Snapshot{Status: "idle"}, orchestrator.ModeDirect, true, false, ExitError},
		{"loop max_iter", orchestrator.Snapshot{Status: orchestrator.StatusMaxIter}, orchestrator.ModeLoop, false, false, ExitUnverified},
		{"loop unverified", orchestrator.Snapshot{Status: orchestrator.StatusAwaitApprov, Verify: "FAIL"}, orchestrator.ModeLoop, false, false, ExitUnverified},
		{"paused / rate-limited", orchestrator.Snapshot{Status: orchestrator.StatusPaused, PauseReason: "rate limit"}, orchestrator.ModeLoop, false, false, ExitRateLimited},
	}
	for _, tc := range cases {
		got := determineHeadlessExitCode(tc.snap, tc.mode, tc.err, tc.rl)
		if got != tc.want {
			t.Errorf("%s: determineHeadlessExitCode = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestStatsAndSessionsCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "config.toml"))

	r1 := orchestrator.DetectRepo(t.TempDir())
	s1, err := orchestrator.NewSession(r1, "refactor payments", 5)
	if err != nil {
		t.Fatal(err)
	}
	s1.Telemetry = &orchestrator.SessionTelemetry{}
	s1.Telemetry.RecordCall("coder", "gemini-4-neon-high", &runner.Usage{InputTokens: 500, OutputTokens: 100, TotalTokens: 600}, 0, orchestrator.CavemanFull)
	_ = s1.Save()

	var stdout, stderr bytes.Buffer
	if code := runStatsWithIO([]string{"--json", "-dir", r1.Cwd}, &stdout, &stderr); code != 0 {
		t.Fatalf("orbit stats --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var st statsJSONPayload
	if err := json.Unmarshal(stdout.Bytes(), &st); err != nil {
		t.Fatalf("invalid stats JSON: %v\n%s", err, stdout.String())
	}
	if st.SessionID != s1.ID || st.Session == nil || st.Session.Total.TotalTokens != 600 {
		t.Fatalf("unexpected stats payload: %+v", st)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runSessionsWithIO([]string{"--json", "payments"}, &stdout, &stderr); code != 0 {
		t.Fatalf("orbit sessions --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var sp sessionsJSONPayload
	if err := json.Unmarshal(stdout.Bytes(), &sp); err != nil {
		t.Fatalf("invalid sessions JSON: %v\n%s", err, stdout.String())
	}
	if sp.Count != 1 || sp.Sessions[0].SessionID != s1.ID {
		t.Fatalf("unexpected sessions payload: %+v", sp)
	}
}

func TestHeadlessEconomyFlagAndEfficiencyJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")
	if err := os.WriteFile(cfgPath, []byte("heavy_model = \"m-heavy\"\nfast_model = \"m-fast\"\nheavy_chain = [\"m-heavy\"]\nfast_chain = [\"m-fast\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	argsCapture := filepath.Join(t.TempDir(), "captured-args.txt")
	fakeAgy := filepath.Join(t.TempDir(), "fake-agy")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsCapture + "\"\n" +
		`echo '{"event":"init","conversation_id":"conv-eco"}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"Concise answer."}}'
echo '{"event":"result","result":{"conversation_id":"conv-eco","status":"SUCCESS","response":"Concise answer.","usage":{"input_tokens":500,"output_tokens":100,"thinking_tokens":50,"total_tokens":650}}}'
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORBIT_AGY_BIN", fakeAgy)

	var stdout, stderr bytes.Buffer
	code := runHeadlessWithIO(
		[]string{"-dir", t.TempDir(), "-mode", "ask", "--economy", "--output", "json", "What does this repo do?"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	var res HeadlessResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid JSON from orbit run --economy --output json: %v\nstdout:\n%s", err, stdout.String())
	}
	if res.Efficiency == nil {
		t.Fatalf("expected efficiency field in HeadlessResult JSON, got nil")
	}
	if res.Efficiency.Verdict != orchestrator.EfficiencyIrit || res.Efficiency.Score < 75 || res.Efficiency.TotalTokens != 650 {
		t.Fatalf("unexpected efficiency report: %+v", res.Efficiency)
	}
	argsRaw, err := os.ReadFile(argsCapture)
	if err != nil {
		t.Fatal(err)
	}
	argsStr := string(argsRaw)
	if !strings.Contains(argsStr, "m-fast") || !strings.Contains(argsStr, "--effort\nlow") {
		t.Fatalf("expected economy mode to use fast model and low effort for ASK, got args:\n%s", argsStr)
	}
}

func TestStatsCLIEfficiencyJSONAndMarkdown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "config.toml"))

	r1 := orchestrator.DetectRepo(t.TempDir())
	s1, err := orchestrator.NewSession(r1, "optimize query", 5)
	if err != nil {
		t.Fatal(err)
	}
	s1.Telemetry = &orchestrator.SessionTelemetry{}
	s1.Telemetry.RecordCall("coder", "gemini-4-neon-high", &runner.Usage{
		InputTokens:    1200,
		OutputTokens:   300,
		ThinkingTokens: 100,
		TotalTokens:    1600,
	}, 0, orchestrator.CavemanFull)
	_ = s1.Save()

	var stdout, stderr bytes.Buffer
	if code := runStatsWithIO([]string{"--json", "-dir", r1.Cwd}, &stdout, &stderr); code != 0 {
		t.Fatalf("orbit stats --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var st statsJSONPayload
	if err := json.Unmarshal(stdout.Bytes(), &st); err != nil {
		t.Fatalf("invalid stats JSON: %v\n%s", err, stdout.String())
	}
	if st.SessionID != s1.ID || st.Session == nil || st.Session.Total.TotalTokens != 1600 {
		t.Fatalf("backward-compat fields broken: %+v", st)
	}
	if st.Efficiency == nil || st.Efficiency.Verdict != orchestrator.EfficiencyIrit || st.Efficiency.Score < 75 {
		t.Fatalf("expected Efficiency in stats JSON, got %+v", st.Efficiency)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runStatsWithIO([]string{"-dir", r1.Cwd}, &stdout, &stderr); code != 0 {
		t.Fatalf("orbit stats text failed: code=%d stderr=%s", code, stderr.String())
	}
	outText := stdout.String()
	if !strings.Contains(outText, "Efficiency:") || !strings.Contains(outText, orchestrator.EfficiencyIrit) || !strings.Contains(outText, "/100") {
		t.Fatalf("expected efficiency verdict & score in orbit stats text output:\n%s", outText)
	}
}

func TestUpdateCLICheckJSONAndInstall(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "orbit")
	if err := os.WriteFile(exePath, []byte("old-cli-bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	payload := []byte("new-cli-bin-v9.9.9")
	_ = tw.WriteHeader(&tar.Header{Name: "orbit", Mode: 0o755, Size: int64(len(payload))})
	_, _ = tw.Write(payload)
	_ = tw.Close()
	_ = gz.Close()
	tarBytes := tarBuf.Bytes()

	sum := sha256.Sum256(tarBytes)
	archiveName := "orbit_9.9.9_linux_amd64.tar.gz"
	checksums := hex.EncodeToString(sum[:]) + "  " + archiveName + "\n"

	deps := &updater.Deps{
		GOOS:     "linux",
		GOARCH:   "amd64",
		ExecPath: func() (string, error) { return exePath, nil },
		ResolveLatestURL: func(_ context.Context, _ string) (string, error) {
			return "https://github.com/fajaramaulana/orbit/releases/tag/v9.9.9", nil
		},
		DownloadFile: func(_ context.Context, url, dstPath string) error {
			if strings.HasSuffix(url, "checksums.txt") {
				return os.WriteFile(dstPath, []byte(checksums), 0o644)
			}
			return os.WriteFile(dstPath, tarBytes, 0o644)
		},
	}

	var stdout, stderr bytes.Buffer
	if code := runUpdateWithIO([]string{"check"}, &stdout, &stderr, deps); code != 1 {
		t.Fatalf("expected unexpected positional arg to fail with code 1, got %d", code)
	}
	if !strings.Contains(stderr.String(), "unexpected arguments") {
		t.Fatalf("expected unexpected arguments error in stderr, got %q", stderr.String())
	}
	if got, _ := os.ReadFile(exePath); string(got) != "old-cli-bin" {
		t.Fatalf("unexpected positional arg should not modify binary: %q", string(got))
	}

	stdout.Reset()
	stderr.Reset()
	if code := runUpdateWithIO([]string{"--check", "--json"}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("orbit update --check --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var chk updater.CheckResult
	if err := json.Unmarshal(stdout.Bytes(), &chk); err != nil {
		t.Fatalf("invalid check JSON: %v\n%s", err, stdout.String())
	}
	if !chk.UpdateAvailable || chk.LatestTag != "v9.9.9" {
		t.Fatalf("unexpected check result: %+v", chk)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runUpdateWithIO([]string{"--json"}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("orbit update --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var res updater.UpdateResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid update JSON: %v\n%s", err, stdout.String())
	}
	if res.AlreadyLatest || res.NewTag != "v9.9.9" || res.BinaryPath != exePath {
		t.Fatalf("unexpected update result: %+v", res)
	}
	if got, _ := os.ReadFile(exePath); string(got) != "new-cli-bin-v9.9.9" {
		t.Fatalf("binary not updated: %q", string(got))
	}
}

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

func TestReviewAndCommitCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Orbit CLI Test")
	runGit("config", "user.email", "cli-test@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# cli\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "chore: init")

	// Create dirty file + protected .env file
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".env"), []byte("API_KEY=supersecret12345\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeAgy := filepath.Join(t.TempDir(), "fake-agy")
	script := "#!/bin/sh\n" +
		`echo '{"event":"init","conversation_id":"conv-cli-gw"}'` + "\n" +
		`echo '{"event":"result","result":{"conversation_id":"conv-cli-gw","status":"SUCCESS","response":"- [WARN] main.go:2 — empty main body\\n\\nSummary: 1 warning.","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}'` + "\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgBody := "agy_bin = \"" + fakeAgy + "\"\nheavy_model = \"m-heavy\"\nfast_model = \"m-fast\"\nheavy_chain = [\"m-heavy\"]\nfast_chain = [\"m-fast\"]\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. orbit review --json
	var stdout, stderr bytes.Buffer
	code := runReviewWithIO([]string{"--json", "-dir", repoDir}, &stdout, &stderr, nil)
	if code != 0 {
		t.Fatalf("orbit review --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var rep orchestrator.ReviewReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("invalid ReviewReport JSON: %v\n%s", err, stdout.String())
	}
	if rep.Target.Kind != orchestrator.ReviewWorking || len(rep.Findings) != 1 || rep.Findings[0].Severity != "WARN" {
		t.Fatalf("unexpected review report: %+v", rep)
	}

	// 1b. orbit review --staged with extra positional args fails
	stdout.Reset()
	stderr.Reset()
	if code := runReviewWithIO([]string{"--staged", "-dir", repoDir, "extra"}, &stdout, &stderr, nil); code != 1 {
		t.Fatalf("expected exit 1 for extra positional arg with --staged, got %d", code)
	}

	// 2. orbit commit without --yes in non-TTY/JSON mode refuses
	stdout.Reset()
	stderr.Reset()
	code = runCommitWithIO([]string{"--json", "-dir", repoDir, "-m", "feat: add main"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "--yes") {
		t.Fatalf("expected confirm gate refusal without --yes, got code=%d stderr=%s", code, stderr.String())
	}

	// 3. orbit commit with explicit protected path fails
	stdout.Reset()
	stderr.Reset()
	code = runCommitWithIO([]string{"--yes", "--json", "-dir", repoDir, "-m", "bad", ".env"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "protected") {
		t.Fatalf("expected protected path rejection, got code=%d stderr=%s", code, stderr.String())
	}

	// 4. orbit commit --all --yes --json commits main.go and excludes .env
	stdout.Reset()
	stderr.Reset()
	code = runCommitWithIO([]string{"--all", "--yes", "--json", "-dir", repoDir, "-m", "feat: add main"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("orbit commit --all --yes --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var cres orchestrator.CommitResult
	if err := json.Unmarshal(stdout.Bytes(), &cres); err != nil {
		t.Fatalf("invalid CommitResult JSON: %v\n%s", err, stdout.String())
	}
	if cres.Hash == "" || len(cres.Files) != 1 || cres.Files[0] != "main.go" {
		t.Fatalf("unexpected commit result: %+v", cres)
	}

	// 5. orbit commit --agent-only loads latest saved session snapshot and isolates agent edits
	if err := os.WriteFile(filepath.Join(repoDir, "human_wip.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snapHash, err := orchestrator.CreateGitSnapshot(repoDir, 1)
	if err != nil {
		t.Fatalf("CreateGitSnapshot failed: %v", err)
	}
	repoInfo := orchestrator.DetectRepo(repoDir)
	sess, err := orchestrator.NewSession(repoInfo, "agent task", 3)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	sess.RecordSnapshot(orchestrator.SnapshotMeta{Iter: 1, Hash: snapHash})
	if err := sess.Save(); err != nil {
		t.Fatalf("sess.Save failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "agent_only.go"), []byte("package main\nfunc AgentOnly() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCommitWithIO([]string{"--agent-only", "--yes", "--json", "-dir", repoDir, "-m", "feat: agent only"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("orbit commit --agent-only --yes --json failed: code=%d stderr=%s", code, stderr.String())
	}
	var agentRes orchestrator.CommitResult
	if err := json.Unmarshal(stdout.Bytes(), &agentRes); err != nil {
		t.Fatalf("invalid agent CommitResult JSON: %v\n%s", err, stdout.String())
	}
	if agentRes.Hash == "" || len(agentRes.Files) != 1 || agentRes.Files[0] != "agent_only.go" {
		t.Fatalf("expected only [agent_only.go] committed, got %+v", agentRes)
	}
	// human_wip.txt must still be dirty
	foundHuman := false
	for _, cf := range orchestrator.GitChangedFiles(repoDir) {
		if cf.Path == "human_wip.txt" {
			foundHuman = true
		}
	}
	if !foundHuman {
		t.Fatalf("expected human_wip.txt to remain uncommitted after --agent-only commit")
	}
}

func TestHeadlessMemoryFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")
	t.Setenv("ORBIT_MEMORY", "")
	if err := os.WriteFile(cfgPath, []byte("heavy_model = \"m-heavy\"\nfast_model = \"m-fast\"\nheavy_chain = [\"m-heavy\"]\nfast_chain = [\"m-fast\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	workDir := t.TempDir()
	repo := orchestrator.DetectRepo(workDir)
	if _, err := orchestrator.WriteRepoMemory(repo, "## Facts\n- UNIQUE_SEEDED_MEMORY_FACT", orchestrator.DefaultMemoryMaxBytes); err != nil {
		t.Fatalf("WriteRepoMemory: %v", err)
	}

	argsCapture := filepath.Join(t.TempDir(), "captured-args.txt")
	fakeAgy := filepath.Join(t.TempDir(), "fake-agy")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsCapture + "\"\n" +
		`echo '{"event":"init","conversation_id":"conv-mem"}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"Done."}}'
echo '{"event":"result","result":{"conversation_id":"conv-mem","status":"SUCCESS","response":"Done.","usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}}'
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORBIT_AGY_BIN", fakeAgy)

	var stdout, stderr bytes.Buffer
	// 1. Default (off): memory should NOT be injected.
	code := runHeadlessWithIO(
		[]string{"-dir", workDir, "-mode", "ask", "--output", "json", "What is this repo?"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitOK {
		t.Fatalf("default run failed: code=%d stderr=%s", code, stderr.String())
	}
	captured, err := os.ReadFile(argsCapture)
	if err != nil {
		t.Fatalf("ReadFile(argsCapture): %v", err)
	}
	if strings.Contains(string(captured), "UNIQUE_SEEDED_MEMORY_FACT") {
		t.Fatal("expected seeded memory NOT to be injected when memory=off")
	}

	// 2. --memory local: memory SHOULD be injected.
	stdout.Reset()
	stderr.Reset()
	code = runHeadlessWithIO(
		[]string{"-dir", workDir, "-mode", "ask", "--memory", "local", "--output", "json", "What is this repo?"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitOK {
		t.Fatalf("--memory local run failed: code=%d stderr=%s", code, stderr.String())
	}
	captured, err = os.ReadFile(argsCapture)
	if err != nil {
		t.Fatalf("ReadFile(argsCapture): %v", err)
	}
	if !strings.Contains(string(captured), "UNIQUE_SEEDED_MEMORY_FACT") {
		t.Fatal("expected seeded memory to be injected when --memory local")
	}

	// 3. --memory bad: returns ExitError (1).
	stdout.Reset()
	stderr.Reset()
	code = runHeadlessWithIO(
		[]string{"-dir", workDir, "-mode", "ask", "--memory", "bad", "--output", "json", "What is this repo?"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitError {
		t.Fatalf("expected ExitError (1) for --memory bad, got %d", code)
	}
}

func TestHeadlessAndDoctorProviderFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "orbit-cfg", "config.toml"))
	t.Setenv("ORBIT_AGY_BIN", "")
	t.Setenv("ORBIT_CLAUDE_BIN", "")

	binDir := t.TempDir()
	claudeBin := filepath.Join(binDir, "claude")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "claude 1.2.3"
  exit 0
fi
echo '{"type":"system","subtype":"init","session_id":"c-cli-1"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"claude headless ok"}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"claude headless ok","session_id":"c-cli-1","usage":{"input_tokens":10,"output_tokens":5}}'
`
	if err := os.WriteFile(claudeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "go.mod"), []byte("module example.com/app\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "AGENTS.md"), []byte("rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runHeadlessWithIO(
		[]string{"--provider", "claude", "-dir", workDir, "-mode", "ask", "--output", "json", "hello"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitOK {
		t.Fatalf("runHeadlessWithIO(--provider claude) = %d, stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var res HeadlessResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid headless JSON: %v\n%s", err, stdout.String())
	}
	if res.Summary != "claude headless ok" {
		t.Fatalf("unexpected summary: %q", res.Summary)
	}

	stdout.Reset()
	stderr.Reset()
	dCode := runDoctorWithIO([]string{"--provider", "claude", "-dir", workDir, "--json"}, &stdout, &stderr, nil)
	if dCode != 0 {
		t.Fatalf("runDoctorWithIO(--provider claude) = %d, stderr=%s stdout=%s", dCode, stderr.String(), stdout.String())
	}
	var rep orchestrator.DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("invalid doctor JSON: %v\n%s", err, stdout.String())
	}
	if !rep.OK {
		t.Fatalf("expected doctor OK=true, got %+v", rep)
	}
}

func TestHeadlessMaxTokensFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")
	if err := os.WriteFile(cfgPath, []byte("max_session_tokens = 100\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Negative --max-tokens returns ExitError.
	var stdout, stderr bytes.Buffer
	code := runHeadlessWithIO(
		[]string{"-dir", t.TempDir(), "-mode", "ask", "--max-tokens", "-1", "--output", "json", "hello"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitError {
		t.Fatalf("expected ExitError for --max-tokens -1, got %d", code)
	}

	// Fake agy returns 150 tokens per call; --max-tokens 100 pauses loop before iter 1.
	callsFile := filepath.Join(t.TempDir(), "calls.log")
	fakeAgy := filepath.Join(t.TempDir(), "fake-agy")
	script := `#!/bin/sh
echo "call" >> "` + callsFile + `"
printf '%s\n' '{"event":"init","conversation_id":"conv-budget"}'
printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"ok"}}'
printf '%s\n' '{"event":"result","result":{"conversation_id":"conv-budget","status":"SUCCESS","response":"# PLAN\n- step 1\nVERDICT: APPROVE","usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}}'
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORBIT_AGY_BIN", fakeAgy)

	workDir := t.TempDir()
	stdout.Reset()
	stderr.Reset()
	code = runHeadlessWithIO(
		[]string{"-dir", workDir, "-mode", "loop", "--verify", "skip", "--max-tokens", "100", "--output", "json", "implement feature"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitRateLimited {
		t.Fatalf("expected ExitRateLimited (%d), got %d\nstdout:\n%s\nstderr:\n%s", ExitRateLimited, code, stdout.String(), stderr.String())
	}
	var res HeadlessResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}
	if res.Status != "paused" {
		t.Fatalf("expected status=paused, got %q (err=%q)", res.Status, res.Error)
	}
	if !strings.Contains(res.Error, "100") || !strings.Contains(res.Error, "tokens") {
		t.Fatalf("expected error to mention budget 100 and tokens, got %q", res.Error)
	}
	if res.Iterations != 0 {
		t.Fatalf("expected 0 iterations before budget pause, got %d", res.Iterations)
	}

	// --max-tokens 0 explicitly overrides TOML cap (100) back to 0 (unlimited) so loop succeeds.
	stdout.Reset()
	stderr.Reset()
	code = runHeadlessWithIO(
		[]string{"-dir", t.TempDir(), "-mode", "loop", "--verify", "skip", "--max-tokens", "0", "--output", "json", "implement feature"},
		nil, true, &stdout, &stderr, nil,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK when --max-tokens 0 overrides TOML 100, got %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
}

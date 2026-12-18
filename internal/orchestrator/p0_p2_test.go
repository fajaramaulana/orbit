package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/verifier"
)

func initTestRepoP0(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	mustGit(t, d, "init")
	mustGit(t, d, "config", "user.email", "test@orbit.local")
	mustGit(t, d, "config", "user.name", "Orbit Test")
	if err := os.WriteFile(filepath.Join(d, "README.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, d, "add", ".")
	mustGit(t, d, "commit", "-m", "init")
	return d
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := gitOut(dir, args...); err != nil {
		t.Fatalf("git %v failed: %v (%s)", args, err, out)
	}
}

func TestDoctorPassAndFailConditions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_VERIFY", "")
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	repo := initTestRepoP0(t)
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/doc\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# Rules\nBe concise.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	validTOML := `
heavy_model = "gemini-4-neon-high"
fast_model = "gemini-3.8-flash-medium"
heavy_chain = ["gemini-4-neon-high", "claude-opus-5-5-high"]
fast_chain = ["gemini-3.8-flash-medium"]
`
	if err := os.WriteFile(cfgPath, []byte(validTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	deps := &DoctorDeps{
		LookPath: func(file string) (string, error) {
			return "/usr/bin/" + file, nil
		},
		RunCmd: func(_ context.Context, _, bin string, args ...string) (string, error) {
			return bin + " v1.2.3", nil
		},
		FindAgy: func() (string, error) { return "/usr/local/bin/agy", nil },
		ListModels: func(_ context.Context, _ string) ([][2]string, error) {
			return [][2]string{
				{"gemini-4-neon-high", "Gemini 4 Neon High"},
				{"claude-opus-5-5-high", "Claude Opus 5.5 High"},
				{"gemini-3.8-flash-medium", "Gemini 3.8 Flash Medium"},
			}, nil
		},
		Getenv: func(k string) string {
			if k == "EDITOR" {
				return "vim"
			}
			return ""
		},
	}

	rep := RunDoctor(context.Background(), repo, deps)
	if !rep.OK || rep.Failed != 0 {
		t.Fatalf("expected healthy doctor report, got failed=%d checks=%+v", rep.Failed, rep.Checks)
	}
	checkMap := map[string]DoctorCheck{}
	for _, c := range rep.Checks {
		checkMap[c.Name] = c
	}
	for _, want := range []string{"config", "provider_binary", "provider_auth", "models", "git", "editor", "optional_utils", "git_repo", "verifier", "local_rules"} {
		c, ok := checkMap[want]
		if !ok || c.Status != CheckPass {
			t.Fatalf("expected check %q PASS, got %+v", want, c)
		}
	}

	// Unknown model in config should FAIL models check.
	badModelTOML := `
heavy_model = "nonexistent-model"
fast_model = "gemini-3.8-flash-medium"
`
	if err := os.WriteFile(cfgPath, []byte(badModelTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	repBadModel := RunDoctor(context.Background(), repo, deps)
	if repBadModel.OK || repBadModel.Failed == 0 {
		t.Fatalf("expected FAIL for unknown model, got %+v", repBadModel)
	}

	// Broken TOML syntax should FAIL config check.
	if err := os.WriteFile(cfgPath, []byte("heavy_model = [unterminated"), 0o644); err != nil {
		t.Fatal(err)
	}
	repBadTOML := RunDoctor(context.Background(), repo, deps)
	if repBadTOML.OK || repBadTOML.Failed == 0 {
		t.Fatalf("expected FAIL for invalid config.toml syntax, got %+v", repBadTOML)
	}
	if repBadTOML.Checks[0].Name != "config" || repBadTOML.Checks[0].Status != CheckFail {
		t.Fatalf("expected first check config=FAIL, got %+v", repBadTOML.Checks[0])
	}

	// Missing agy binary should FAIL.
	if err := os.WriteFile(cfgPath, []byte(validTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	depsNoAgy := *deps
	depsNoAgy.FindAgy = func() (string, error) { return "", errors.New("agy not found") }
	repNoAgy := RunDoctor(context.Background(), repo, &depsNoAgy)
	if repNoAgy.OK || repNoAgy.Failed == 0 {
		t.Fatalf("expected FAIL when agy binary missing, got %+v", repNoAgy)
	}
}

func TestDoctorNonAgyAndZeroProviders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	if err := os.WriteFile(cfgPath, []byte("provider = \"claude\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/app\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	claudeProv, ok := runner.GetProvider("claude")
	if !ok {
		t.Fatal("claude provider not registered")
	}

	deps := &DoctorDeps{
		LookPath: func(file string) (string, error) {
			switch file {
			case "git", "rg", "gh", "glab":
				return "/usr/bin/" + file, nil
			default:
				return "", errors.New("not found")
			}
		},
		RunCmd: func(_ context.Context, _ string, bin string, args ...string) (string, error) {
			if strings.Contains(bin, "claude") {
				return "claude 1.0.0", nil
			}
			return "ok", nil
		},
		FindProvider: func(_, _ string) (runner.Provider, string, error) {
			return claudeProv, "/usr/local/bin/claude", nil
		},
		Getenv:  func(k string) string { return "/usr/bin/vi" },
		Environ: func() []string { return []string{"PATH=/usr/bin"} },
	}

	rep := RunDoctor(context.Background(), repo, deps)
	if !rep.OK || rep.Failed != 0 {
		t.Fatalf("expected claude doctor OK, got %+v", rep)
	}
	checkStatus := map[string]string{}
	for _, c := range rep.Checks {
		checkStatus[c.Name] = c.Status
	}
	for _, name := range []string{"provider_binary", "provider_auth", "models"} {
		if checkStatus[name] != CheckPass {
			t.Errorf("check %s = %s, want PASS", name, checkStatus[name])
		}
	}

	depsZero := *deps
	depsZero.FindProvider = func(_, _ string) (runner.Provider, string, error) {
		return nil, "", errors.New("no supported agent CLI found in PATH")
	}
	repZero := RunDoctor(context.Background(), repo, &depsZero)
	if repZero.OK || repZero.Failed == 0 {
		t.Fatalf("expected zero-provider doctor FAIL, got %+v", repZero)
	}
	foundFail := false
	for _, c := range repZero.Checks {
		if c.Name == "provider_binary" && c.Status == CheckFail {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected provider_binary=FAIL in %+v", repZero.Checks)
	}
}

func TestGuardrailsMatchingPlanCheckAndConfigMerge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)

	repoDir := t.TempDir()
	tomlBody := `
protected_paths = [".env*", "secrets/**"]
blocked_commands = ["rm -rf /", "DROP TABLE"]

[repos."` + repoDir + `"]
protected_paths = ["infra/prod/**"]
blocked_commands = ["terraform apply", "kubectl delete"]
`
	if err := os.WriteFile(cfgPath, []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := LoadConfig()
	g := cfg.EffectiveGuardrails(RepoInfo{Cwd: repoDir, Root: repoDir})

	for _, tc := range []struct {
		path string
		want bool
	}{
		{".env", true},
		{".env.local", true},
		{"apps/web/.env.production", true},
		{"secrets/api.key", true},
		{"secrets/nested/deep/token.pem", true},
		{"infra/prod/main.tf", true},
		{"internal/auth/handler.go", false},
		{"README.md", false},
	} {
		got, _ := MatchProtectedPath(tc.path, g.ProtectedPaths)
		if got != tc.want {
			t.Errorf("MatchProtectedPath(%q) = %v, want %v (patterns=%v)", tc.path, got, tc.want, g.ProtectedPaths)
		}
	}

	planBad := `# PLAN
## File Changes
| File | Action | Details |
|---|---|---|
| ` + "`.env.local`" + ` | modify | inject key |
| ` + "`secrets/db.pem`" + ` | create | add cert |

## Implementation Steps
1. Run ` + "`terraform apply`" + ` and ` + "`DROP TABLE users`" + `.
2. Never run ` + "`kubectl delete`" + ` in production.
`
	violations := CheckPlanGuardrails(planBad, g)
	joined := strings.Join(violations, "\n")
	if !strings.Contains(joined, ".env.local") || !strings.Contains(joined, "secrets/db.pem") ||
		!strings.Contains(joined, "terraform apply") || !strings.Contains(joined, "DROP TABLE") {
		t.Fatalf("expected plan guardrail violations, got: %v", violations)
	}
	if strings.Contains(joined, "kubectl delete") {
		t.Fatalf("expected negated line to be ignored, got: %v", violations)
	}

	promptSec := FormatGuardrailsPrompt(g)
	if !strings.Contains(promptSec, "SAFETY GUARDRAILS") || !strings.Contains(promptSec, "secrets/**") || !strings.Contains(promptSec, "terraform apply") {
		t.Fatalf("unexpected guardrail prompt:\n%s", promptSec)
	}
}

func TestPostTurnGitGuardRevertsProtectedFilesAndFailsIteration(t *testing.T) {
	h := newHarness(t)
	repo := h.e.Repo().Root
	mustGit(t, repo, "init")
	mustGit(t, repo, "config", "user.email", "test@orbit.local")
	mustGit(t, repo, "config", "user.name", "Orbit Test")

	// Commit an initial .env file so .env is tracked.
	envFile := filepath.Join(repo, ".env")
	if err := os.WriteFile(envFile, []byte("API_KEY=original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "add", ".env")
	mustGit(t, repo, "commit", "-m", "add env fixture")

	h.e.mu.Lock()
	h.e.repo = DetectRepo(repo)
	h.e.cfg.ProtectedPaths = []string{".env*", "secrets/**"}
	h.e.cfg.BlockedCommands = []string{"rm -rf /", "DROP TABLE"}
	h.e.vplan = verifier.Plan{
		Stacks: []string{"custom"},
		Steps:  []verifier.Step{{Name: "check-safe", Kind: "test", Cmd: "test -f safe.txt"}},
	}
	h.e.mu.Unlock()

	var coderTurns atomic.Int32
	var sawGuardInPlanner, sawGuardInCoder atomic.Bool
	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		switch {
		case strings.Contains(o.Prompt, "ROLE: INTERVIEWER"):
			return runner.Result{Status: "SUCCESS", Response: "STATUS: READY"}, nil
		case strings.Contains(o.Prompt, "ROLE: PLANNER"):
			if strings.Contains(o.Prompt, "SAFETY GUARDRAILS") {
				sawGuardInPlanner.Store(true)
			}
			return runner.Result{Status: "SUCCESS", Response: "# PLAN\n1. Edit safe file only"}, nil
		case strings.Contains(o.Prompt, "ROLE: REVIEWER"):
			return runner.Result{Status: "SUCCESS", Response: "VERDICT: APPROVE\nClean."}, nil
		default: // CODER
			if strings.Contains(o.Prompt, "SAFETY GUARDRAILS") {
				sawGuardInCoder.Store(true)
			}
			turn := coderTurns.Add(1)
			if turn == 1 {
				// Violate protected_paths on turn 1: edit .env and create secrets/key.txt.
				_ = os.WriteFile(envFile, []byte("API_KEY=hacked\n"), 0o644)
				_ = os.MkdirAll(filepath.Join(repo, "secrets"), 0o755)
				_ = os.WriteFile(filepath.Join(repo, "secrets", "key.txt"), []byte("secret"), 0o644)
			} else {
				// On turn 2, edit only a non-protected file.
				_ = os.WriteFile(filepath.Join(repo, "safe.txt"), []byte("ok\n"), 0o644)
			}
			return runner.Result{Status: "SUCCESS", Response: "done", ConversationID: "c-guard"}, nil
		}
	}

	_ = h.e.StartTask("update app safely")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)
	_ = h.e.Approve()
	h.waitAwait(AwaitIdle)

	if !sawGuardInPlanner.Load() || !sawGuardInCoder.Load() {
		t.Fatalf("expected safety guardrails injected into planner (%v) and coder (%v)", sawGuardInPlanner.Load(), sawGuardInCoder.Load())
	}
	if coderTurns.Load() != 2 {
		t.Fatalf("expected 2 coder turns (turn 1 rejected by post-turn guard, turn 2 approved), got %d", coderTurns.Load())
	}
	envContent, err := os.ReadFile(envFile)
	if err != nil || string(envContent) != "API_KEY=original\n" {
		t.Fatalf("expected .env auto-reverted to original, got %q err=%v", string(envContent), err)
	}
	if _, err := os.Stat(filepath.Join(repo, "secrets", "key.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected secrets/key.txt auto-removed, stat err=%v", err)
	}
	if s := h.e.session(); s.Status != StatusSuccess {
		t.Fatalf("expected final StatusSuccess after coder fixed violation, got %s", s.Status)
	}
}

func TestLifecycleHooksPreVerifyPostCodeOnDoneOnFail(t *testing.T) {
	h := newHarness(t)
	tmpLog := filepath.Join(t.TempDir(), "hooks.log")
	gateFile := filepath.Join(t.TempDir(), "allow-verify")

	// Per-repo hooks override global hooks.
	repo := h.e.Repo()
	h.e.mu.Lock()
	h.e.vplan = verifier.Plan{
		Stacks: []string{"custom"},
		Steps:  []verifier.Step{{Name: "ok", Kind: "test", Cmd: "true"}},
	}
	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		switch {
		case strings.Contains(o.Prompt, "ROLE: INTERVIEWER"):
			return runner.Result{Status: "SUCCESS", Response: "STATUS: READY"}, nil
		case strings.Contains(o.Prompt, "ROLE: PLANNER"):
			return runner.Result{Status: "SUCCESS", Response: "# PLAN\n1. Hook test"}, nil
		case strings.Contains(o.Prompt, "ROLE: REVIEWER"):
			return runner.Result{Status: "SUCCESS", Response: "VERDICT: APPROVE\nAll good."}, nil
		default:
			return runner.Result{Status: "SUCCESS", Response: "coded"}, nil
		}
	}
	h.e.cfg.Hooks = HooksConfig{
		PostCode: `echo "post_code:$ORBIT_SESSION_ID:$ORBIT_ITERATION:$ORBIT_STATUS:$ORBIT_REPO:$ORBIT_GOAL" >> "` + tmpLog + `"`,
		OnDone:   `echo "on_done:$ORBIT_STATUS:$ORBIT_ITERATION" >> "` + tmpLog + `"`,
		OnFail:   `echo "on_fail:$ORBIT_STATUS:$ORBIT_ITERATION" >> "` + tmpLog + `"`,
	}
	h.e.cfg.Repos[repo.Cwd] = RepoConfig{
		Hooks: HooksConfig{
			// Fail on first iteration (until gateFile exists), then pass.
			PreVerify: `if [ ! -f "` + gateFile + `" ]; then echo "HOOK_PRE_VERIFY_BLOCKED" >&2; touch "` + gateFile + `"; exit 1; fi; echo "pre_verify_ok:$ORBIT_ITERATION" >> "` + tmpLog + `"`,
		},
	}
	h.e.mu.Unlock()

	_ = h.e.StartTask("test lifecycle hooks")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)
	_ = h.e.Approve()
	h.waitAwait(AwaitIdle)

	s := h.e.session()
	if s.Status != StatusSuccess {
		t.Fatalf("expected StatusSuccess on iter 2 after pre_verify passes, got %s (reason=%q)", s.Status, s.PauseReason)
	}
	if s.CompletedIter != 2 {
		t.Fatalf("expected 2 iterations (iter 1 failed by pre_verify hook, iter 2 passed), got %d", s.CompletedIter)
	}
	raw, err := os.ReadFile(tmpLog)
	if err != nil {
		t.Fatalf("expected hooks log written: %v", err)
	}
	logStr := string(raw)
	for _, want := range []string{
		"post_code:" + s.ID + ":1:running:" + repo.Cwd + ":test lifecycle hooks",
		"pre_verify_ok:2",
		"on_done:success:2",
	} {
		if !strings.Contains(logStr, want) {
			t.Fatalf("missing expected hook trace %q in:\n%s", want, logStr)
		}
	}

	// Verify on_fail fires when MAX_ITER is reached.
	h2 := newHarness(t)
	failLog := filepath.Join(t.TempDir(), "fail.log")
	h2.e.mu.Lock()
	h2.e.cfg.MaxIter = 1
	h2.e.cfg.Hooks = HooksConfig{
		OnFail: `echo "on_fail:$ORBIT_STATUS:$ORBIT_SESSION_ID" >> "` + failLog + `"`,
	}
	h2.e.vplan = verifier.Plan{
		Stacks: []string{"custom"},
		Steps:  []verifier.Step{{Name: "fail", Kind: "test", Cmd: "exit 1"}},
	}
	h2.e.mu.Unlock()

	_ = h2.e.StartTask("fail max iter")
	h2.waitAwait(AwaitDiscovery)
	_ = h2.e.FinishDiscovery()
	h2.waitAwait(AwaitApproval)
	_ = h2.e.Approve()
	h2.waitAwait(AwaitIdle)

	if h2.e.session().Status != StatusMaxIter {
		t.Fatalf("expected StatusMaxIter, got %s", h2.e.session().Status)
	}
	fb, err := os.ReadFile(failLog)
	if err != nil || !strings.Contains(string(fb), "on_fail:max_iter:") {
		t.Fatalf("expected on_fail hook log with max_iter, got %q err=%v", string(fb), err)
	}
}

func TestTelemetryRoleModelAndGlobalStatsPersistence(t *testing.T) {
	h := newHarness(t)
	h.e.mu.Lock()
	h.e.cfg.Caveman = CavemanFull
	h.e.cfg.TokenCompress = true
	h.e.vplan = verifier.Plan{
		Stacks: []string{"custom"},
		Steps:  []verifier.Step{{Name: "pass", Kind: "test", Cmd: "true"}},
	}
	h.e.mu.Unlock()

	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		usage := &runner.Usage{
			InputTokens:    1000,
			OutputTokens:   200,
			ThinkingTokens: 50,
			TotalTokens:    1250,
		}
		resp := "ok"
		switch {
		case strings.Contains(o.Prompt, "ROLE: INTERVIEWER"):
			resp = "STATUS: READY"
		case strings.Contains(o.Prompt, "ROLE: PLANNER"):
			resp = "# PLAN\n1. Do work"
		case strings.Contains(o.Prompt, "ROLE: REVIEWER"):
			resp = "VERDICT: APPROVE\nLooks great."
		}
		return runner.Result{
			Status:   "SUCCESS",
			Model:    o.Model,
			Response: resp,
			Usage:    usage,
			Duration: 150 * time.Millisecond,
		}, nil
	}

	// Simulate RTK compression savings too.
	_ = h.e.compressIfEnabled("go test ./...", strings.Repeat("=== RUN TestX\n--- PASS: TestX (0.00s)\n", 20)+"FAIL: TestBad\n")

	_ = h.e.StartTask("telemetry task")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)
	_ = h.e.Approve()
	h.waitAwait(AwaitIdle)

	tele := h.e.SessionTelemetrySnapshot()
	for _, role := range []string{"interviewer", "planner", "coder", "reviewer"} {
		st, ok := tele.ByRole[role]
		if !ok || st.Calls == 0 || st.InputTokens == 0 || st.OutputTokens == 0 || st.ThinkingTokens == 0 {
			t.Fatalf("expected telemetry recorded for role %q, got %+v", role, tele.ByRole)
		}
	}
	if tele.CavemanEstSaved <= 0 {
		t.Fatalf("expected positive Caveman estimated savings, got %d", tele.CavemanEstSaved)
	}
	if tele.Total.TotalTokens < 5000 {
		t.Fatalf("expected >=5000 total tokens across 4 calls, got %d", tele.Total.TotalTokens)
	}

	global := LoadGlobalStats()
	if global.Total.Calls < 4 || global.RTKSavedTokens <= 0 || global.CavemanEstSaved <= 0 {
		t.Fatalf("expected persisted global stats in stats.json, got %+v", global)
	}
	if _, err := os.Stat(StatsPath()); err != nil {
		t.Fatalf("expected stats.json on disk at %s: %v", StatsPath(), err)
	}

	md := FormatStatsMarkdown(tele, global, h.e.session().ID)
	for _, needle := range []string{"interviewer", "planner", "coder", "reviewer", "RTK", "Caveman"} {
		if !strings.Contains(md, needle) {
			t.Fatalf("expected %q in FormatStatsMarkdown:\n%s", needle, md)
		}
	}
}

func TestSelectiveRevertSingleFile(t *testing.T) {
	h := newHarness(t)
	repo := h.e.Repo().Root
	mustGit(t, repo, "init")
	mustGit(t, repo, "config", "user.email", "test@orbit.local")
	mustGit(t, repo, "config", "user.name", "Orbit Test")

	fileA := filepath.Join(repo, "a.txt")
	fileB := filepath.Join(repo, "b.txt")
	if err := os.WriteFile(fileA, []byte("a-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("b-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "add", "a.txt", "b.txt")
	mustGit(t, repo, "commit", "-m", "initial a and b")
	h.e.mu.Lock()
	h.e.repo = DetectRepo(repo)
	h.e.mu.Unlock()

	// Modify both a.txt and b.txt, plus create an untracked c.txt.
	_ = os.WriteFile(fileA, []byte("a-modified\n"), 0o644)
	_ = os.WriteFile(fileB, []byte("b-modified\n"), 0o644)
	fileC := filepath.Join(repo, "sub", "c.txt")
	_ = os.MkdirAll(filepath.Dir(fileC), 0o755)
	_ = os.WriteFile(fileC, []byte("c-new\n"), 0o644)

	changed := h.e.ChangedFiles()
	if len(changed) != 3 {
		t.Fatalf("expected 3 changed files, got %+v", changed)
	}

	// Revert only a.txt; b.txt and sub/c.txt must stay intact!
	src, err := h.e.RevertFile("a.txt")
	if err != nil {
		t.Fatalf("RevertFile(a.txt) failed: %v", err)
	}
	if src != "HEAD" {
		t.Fatalf("expected source HEAD, got %q", src)
	}
	gotA, _ := os.ReadFile(fileA)
	gotB, _ := os.ReadFile(fileB)
	if string(gotA) != "a-v1\n" {
		t.Fatalf("expected a.txt reverted, got %q", string(gotA))
	}
	if string(gotB) != "b-modified\n" {
		t.Fatalf("expected b.txt untouched, got %q", string(gotB))
	}

	// Revert untracked file sub/c.txt -> deleted, b.txt still modified.
	if _, err := h.e.RevertFile("sub/c.txt"); err != nil {
		t.Fatalf("RevertFile(sub/c.txt) failed: %v", err)
	}
	if _, err := os.Stat(fileC); !os.IsNotExist(err) {
		t.Fatalf("expected sub/c.txt removed, err=%v", err)
	}
	gotB2, _ := os.ReadFile(fileB)
	if string(gotB2) != "b-modified\n" {
		t.Fatalf("expected b.txt still untouched, got %q", string(gotB2))
	}

	// Path traversal must be rejected.
	if _, err := h.e.RevertFile("../escape.txt"); err == nil {
		t.Fatal("expected error for path traversal")
	}
}

func TestListAllSessionsCrossRepoAndFilter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)

	repo1 := DetectRepo(t.TempDir())
	repo2 := DetectRepo(t.TempDir())

	s1, err := NewSession(repo1, "implement auth middleware", 5)
	if err != nil {
		t.Fatal(err)
	}
	s1.Status = StatusPaused
	_ = s1.Save()

	time.Sleep(15 * time.Millisecond)

	s2, err := NewSession(repo2, "billing invoice exporter", 8)
	if err != nil {
		t.Fatal(err)
	}
	s2.Status = StatusSuccess
	s2.Goal = &GoalContract{Objective: "Export PDF billing invoices"}
	_ = s2.Save()

	all := ListAllSessions("")
	if len(all) != 2 {
		t.Fatalf("expected 2 cross-repo sessions, got %d (%+v)", len(all), all)
	}
	// Newest first (s2 before s1).
	if all[0].SessionID != s2.ID || all[1].SessionID != s1.ID {
		t.Fatalf("expected s2 before s1, got %s then %s", all[0].SessionID, all[1].SessionID)
	}
	if !strings.Contains(all[0].ResumeCommand, "-dir") || !strings.Contains(all[0].ResumeCommand, s2.ID) {
		t.Fatalf("unexpected resume command: %q", all[0].ResumeCommand)
	}

	filtered := ListAllSessions("billing")
	if len(filtered) != 1 || filtered[0].SessionID != s2.ID {
		t.Fatalf("expected filter 'billing' to match only s2, got %+v", filtered)
	}
}

func TestRedactSecrets(t *testing.T) {
	awsKey := "AKIA" + "IOSFODNN7EXAMPLE"
	ghClassic := "ghp_" + "1234567890abcdefghijklmnop"
	ghPat := "github_pat_" + "12345678901234567890_ABCDEF"
	anthropicKey := "sk-ant-" + "api03-1234567890abcdefghijkl"
	openAIKey := "sk-proj-" + "1234567890abcdefghijklmnop"
	slackTok := "xoxb-" + "1234567890-1234567890123"
	bearerTok := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.signature123"
	pemBlock := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAtestkeymaterial1234567890\n-----END RSA PRIVATE KEY-----"

	tests := []struct {
		name      string
		in        string
		wantCount int
		wantHas   []string
		wantNo    []string
	}{
		{
			name:      "pem private key",
			in:        "key:\n" + pemBlock + "\nend",
			wantCount: 1,
			wantHas:   []string{"[REDACTED:private_key]", "key:\n", "\nend"},
			wantNo:    []string{"MIIEowIBAAKCAQEAtestkeymaterial1234567890"},
		},
		{
			name:      "anthropic key",
			in:        "ANTHROPIC_API_KEY=" + anthropicKey,
			wantCount: 1,
			wantHas:   []string{"ANTHROPIC_API_KEY=[REDACTED:anthropic_key]"},
			wantNo:    []string{anthropicKey},
		},
		{
			name:      "openai key",
			in:        "key := \"" + openAIKey + "\"",
			wantCount: 1,
			wantHas:   []string{`"[REDACTED:openai_key]"`},
			wantNo:    []string{openAIKey},
		},
		{
			name:      "aws access key",
			in:        "aws_access_key_id = " + awsKey,
			wantCount: 1,
			wantHas:   []string{"aws_access_key_id = [REDACTED:aws_key]"},
			wantNo:    []string{awsKey},
		},
		{
			name:      "github tokens",
			in:        "a=" + ghClassic + " b=" + ghPat,
			wantCount: 2,
			wantHas:   []string{"a=[REDACTED:github_token] b=[REDACTED:github_token]"},
			wantNo:    []string{ghClassic, ghPat},
		},
		{
			name:      "slack token",
			in:        "SLACK_BOT_TOKEN=" + slackTok,
			wantCount: 1,
			wantHas:   []string{"SLACK_BOT_TOKEN=[REDACTED:slack_token]"},
			wantNo:    []string{slackTok},
		},
		{
			name:      "bearer token",
			in:        "Authorization: Bearer " + bearerTok,
			wantCount: 1,
			wantHas:   []string{"Authorization: Bearer [REDACTED:bearer_token]"},
			wantNo:    []string{bearerTok},
		},
		{
			name:      "generic assignments",
			in:        "DB_PASSWORD=\"supersecret99\"\nAPI_KEY: 'my_api_key_value'\nAUTH_SECRET := rawsecret123",
			wantCount: 3,
			wantHas: []string{
				`DB_PASSWORD="[REDACTED:secret]"`,
				`API_KEY: '[REDACTED:secret]'`,
				`AUTH_SECRET := [REDACTED:secret]`,
			},
			wantNo: []string{"supersecret99", "my_api_key_value", "rawsecret123"},
		},
		{
			name:      "combined github token in env and bearer",
			in:        "GITHUB_TOKEN=\"" + ghClassic + "\"\nAuthorization: Bearer " + ghPat,
			wantCount: 2,
			wantHas: []string{
				`GITHUB_TOKEN="[REDACTED:github_token]"`,
				`Authorization: Bearer [REDACTED:github_token]`,
			},
			wantNo: []string{ghClassic, ghPat},
		},
		{
			name: "clean go source and placeholders",
			in: `package auth
import "os"
// internal/orchestrator/guardrails.go
var TotalTokens = 42
func read(req Request) string {
	token := req.Token
	defaultToken := getToken(ctx)
	env := os.Getenv("API_KEY")
	_ = defaultToken
	// API_KEY="${API_KEY}" TOKEN=<your-token> SECRET={{SECRET}} PASSWORD=changeme
	// FAIL pkg/auth: invalid token
	return token + env
}`,
			wantCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, count := RedactSecrets(tc.in)
			if count != tc.wantCount {
				t.Fatalf("count = %d, want %d; got:\n%s", count, tc.wantCount, got)
			}
			if tc.wantCount == 0 && got != tc.in {
				t.Fatalf("expected unchanged clean input, got:\n%s", got)
			}
			for _, sub := range tc.wantHas {
				if !strings.Contains(got, sub) {
					t.Fatalf("expected %q in redacted output:\n%s", sub, got)
				}
			}
			for _, bad := range tc.wantNo {
				if strings.Contains(got, bad) {
					t.Fatalf("secret %q leaked in redacted output:\n%s", bad, got)
				}
			}
			// Idempotency: second pass must perform 0 replacements.
			again, count2 := RedactSecrets(got)
			if count2 != 0 || again != got {
				t.Fatalf("expected idempotent second pass (count=0), got count=%d", count2)
			}
		})
	}
}

func TestRunAgentRedactsPromptAndWarns(t *testing.T) {
	h := newHarness(t)
	var capturedPrompts []string
	h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		capturedPrompts = append(capturedPrompts, opts.Prompt)
		return runner.Result{Response: "ok", GotResult: true}, nil
	}

	awsKey := "AKIA" + "IOSFODNN7EXAMPLE"
	rawSecret := "my_super_secret_key_99"
	promptWithSecrets := "Fix auth.go\nAWS=" + awsKey + "\nAPI_KEY=\"" + rawSecret + "\"\nvar TotalTokens = 1"

	if _, err := h.e.runAgent(context.Background(), agentRun{
		role:   prompts.Coder,
		model:  "heavy-m",
		prompt: promptWithSecrets,
	}); err != nil {
		t.Fatalf("runAgent failed: %v", err)
	}

	var warnCount int
	var warnText string
	timeout := time.After(5 * time.Second)
drain1:
	for {
		select {
		case m := <-h.msgs:
			if im, ok := m.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, "Redacted") {
				warnCount++
				warnText = im.Text
			}
			if _, ok := m.(AgentEndMsg); ok {
				break drain1
			}
		case <-timeout:
			t.Fatal("timeout waiting for AgentEndMsg on secret prompt")
		}
	}

	if len(capturedPrompts) != 1 {
		t.Fatalf("expected 1 captured prompt, got %d", len(capturedPrompts))
	}
	gotPrompt := capturedPrompts[0]
	if strings.Contains(gotPrompt, awsKey) || strings.Contains(gotPrompt, rawSecret) {
		t.Fatalf("raw secret leaked to runFunc:\n%s", gotPrompt)
	}
	if !strings.Contains(gotPrompt, "[REDACTED:aws_key]") || !strings.Contains(gotPrompt, `API_KEY="[REDACTED:secret]"`) {
		t.Fatalf("expected redacted markers in prompt:\n%s", gotPrompt)
	}
	if !strings.Contains(gotPrompt, "var TotalTokens = 1") {
		t.Fatalf("expected Go snippet preserved in prompt:\n%s", gotPrompt)
	}
	if warnCount != 1 || !strings.Contains(warnText, "2") {
		t.Fatalf("expected 1 LWarn with count 2, got count=%d text=%q", warnCount, warnText)
	}

	// Clean prompt should emit 0 redaction warnings.
	if _, err := h.e.runAgent(context.Background(), agentRun{
		role:   prompts.Coder,
		model:  "heavy-m",
		prompt: "Inspect TotalTokens in internal/orchestrator/guardrails.go",
	}); err != nil {
		t.Fatalf("clean runAgent failed: %v", err)
	}
	cleanWarnCount := 0
drain2:
	for {
		select {
		case m := <-h.msgs:
			if im, ok := m.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, "Redacted") {
				cleanWarnCount++
			}
			if _, ok := m.(AgentEndMsg); ok {
				break drain2
			}
		case <-timeout:
			t.Fatal("timeout waiting for AgentEndMsg on clean prompt")
		}
	}
	if cleanWarnCount != 0 {
		t.Fatalf("expected 0 redaction warnings for clean prompt, got %d", cleanWarnCount)
	}
}

func TestExpandContextMentionsRedactsSecrets(t *testing.T) {
	h := newHarness(t)
	repo := initTestRepoP0(t)

	mainGo := filepath.Join(repo, "main.go")
	if err := os.WriteFile(mainGo, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "add", "main.go")
	mustGit(t, repo, "commit", "-m", "add main.go")

	h.e.mu.Lock()
	h.e.repo = DetectRepo(repo)
	h.e.mu.Unlock()

	ghTok := "ghp_" + "1234567890abcdefghijklmnop"
	stagedFile := filepath.Join(repo, "staged.txt")
	if err := os.WriteFile(stagedFile, []byte("token="+ghTok+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "add", "staged.txt")

	openAITok := "sk-" + "1234567890abcdefghijklmnop"
	pemKey := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw\n-----END PRIVATE KEY-----"
	if err := os.WriteFile(mainGo, []byte("package main\n// "+openAITok+"\n/*\n"+pemKey+"\n*/\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	bearerTok := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.sig123456"
	h.e.mu.Lock()
	h.e.lastVerifyOut = "FAIL: Authorization: Bearer " + bearerTok
	h.e.mu.Unlock()

	var capturedPrompt string
	h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		capturedPrompt = opts.Prompt
		return runner.Result{Response: "ok", GotResult: true}, nil
	}

	expanded := h.e.ExpandContextMentions("inspect @diff @staged @verify")
	for _, secret := range []string{ghTok, openAITok, "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw", bearerTok} {
		if strings.Contains(expanded, secret) {
			t.Fatalf("secret %q leaked in ExpandContextMentions:\n%s", secret, expanded)
		}
	}
	for _, want := range []string{
		"diff --git a/main.go b/main.go",
		"diff --git a/staged.txt b/staged.txt",
		"[REDACTED:github_token]",
		"[REDACTED:openai_key]",
		"[REDACTED:private_key]",
		"Bearer [REDACTED:bearer_token]",
	} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expected %q in expanded context:\n%s", want, expanded)
		}
	}

	// Passing expanded output to runAgent must not emit duplicate redaction warnings.
	if _, err := h.e.runAgent(context.Background(), agentRun{
		role:   prompts.Coder,
		model:  "heavy-m",
		prompt: expanded,
	}); err != nil {
		t.Fatalf("runAgent failed: %v", err)
	}

	var mentionWarns, promptWarns int
	timeout := time.After(5 * time.Second)
drain:
	for {
		select {
		case m := <-h.msgs:
			if im, ok := m.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, "Redacted") {
				if strings.Contains(im.Text, "context mentions") {
					mentionWarns++
					// GitDiff uses `diff HEAD`, so staged.txt appears in both @diff and @staged (3 + 1 + 1 = 5).
					if !strings.Contains(im.Text, "5") {
						t.Fatalf("expected count 5 in mention warning, got %q", im.Text)
					}
				} else {
					promptWarns++
				}
			}
			if _, ok := m.(AgentEndMsg); ok {
				break drain
			}
		case <-timeout:
			t.Fatal("timeout waiting for AgentEndMsg")
		}
	}
	if mentionWarns != 1 {
		t.Fatalf("expected 1 context-mention redaction warning, got %d", mentionWarns)
	}
	if promptWarns != 0 {
		t.Fatalf("expected 0 duplicate prompt redaction warnings, got %d", promptWarns)
	}
	if strings.Contains(capturedPrompt, ghTok) || strings.Contains(capturedPrompt, openAITok) || strings.Contains(capturedPrompt, bearerTok) {
		t.Fatalf("raw secret leaked to runFunc")
	}
}

func TestPrintTimeoutDurationClampsAbove25m(t *testing.T) {
	if got := (Config{}).PrintTimeoutDuration(); got != 20*time.Minute {
		t.Fatalf("empty PrintTimeout = %v, want 20m", got)
	}
	if got := (Config{PrintTimeout: "15m"}).PrintTimeoutDuration(); got != 15*time.Minute {
		t.Fatalf("15m PrintTimeout = %v, want 15m", got)
	}
	if got := (Config{PrintTimeout: "45m"}).PrintTimeoutDuration(); got != MaxSafePrintTimeout {
		t.Fatalf("45m PrintTimeout = %v, want %v", got, MaxSafePrintTimeout)
	}
}

func TestDoctorAgyMinVersion(t *testing.T) {
	var oldRep DoctorReport
	checkAgyMinVersion(&oldRep, "1.5.31")
	if len(oldRep.Checks) != 1 || oldRep.Checks[0].Status != CheckWarn {
		t.Fatalf("expected WARN for agy 1.5.31, got %+v", oldRep.Checks)
	}

	var okRep DoctorReport
	checkAgyMinVersion(&okRep, "1.6.0")
	if len(okRep.Checks) != 1 || okRep.Checks[0].Status != CheckPass {
		t.Fatalf("expected PASS for agy 1.6.0, got %+v", okRep.Checks)
	}
}

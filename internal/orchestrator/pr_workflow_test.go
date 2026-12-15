package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/runner"
)

func initTestRepoWithBareOrigin(t *testing.T, remoteURL string) (workDir, bareDir string) {
	t.Helper()
	bareDir = t.TempDir()
	mustGit(t, bareDir, "init", "--bare")

	workDir = initTestRepoP0(t)
	// Ensure initial branch is named main for deterministic tests.
	mustGit(t, workDir, "branch", "-M", "main")
	mustGit(t, workDir, "remote", "add", "origin", bareDir)
	mustGit(t, workDir, "push", "-u", "origin", "main")
	if remoteURL != "" {
		// Override origin URL only when testing URL parsing via stubbed git commands;
		// for real git push tests leave bareDir as origin.
		_ = remoteURL
	}
	return workDir, bareDir
}

func runRealGit(ctx context.Context, dir, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDetectGitPlatform(t *testing.T) {
	cases := []struct {
		url  string
		want GitPlatform
	}{
		{"https://github.com/org/repo.git", PlatformGitHub},
		{"git@github.com:org/repo.git", PlatformGitHub},
		{"ssh://git@github.enterprise.local/org/repo.git", PlatformGitHub},
		{"https://gitlab.com/group/repo.git", PlatformGitLab},
		{"git@gitlab.com:group/repo.git", PlatformGitLab},
		{"https://git.internal.company/team/service.git", PlatformGitLab},
		{"", PlatformUnknown},
	}
	for _, tc := range cases {
		if got := DetectGitPlatform(tc.url); got != tc.want {
			t.Fatalf("DetectGitPlatform(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

func TestValidatePRWorkflowCommand(t *testing.T) {
	blocked := []struct {
		bin  string
		args []string
	}{
		{"gh", []string{"pr", "merge", "12"}},
		{"glab", []string{"mr", "merge", "12"}},
		{"git", []string{"branch", "-d", "feature/x"}},
		{"git", []string{"branch", "-D", "development"}},
		{"git", []string{"branch", "--delete", "main"}},
		{"git", []string{"push", "origin", "--delete", "feature/x"}},
		{"git", []string{"push", "origin", ":feature/x"}},
		{"git", []string{"push", "--force", "origin", "development"}},
		{"git", []string{"push", "-f", "origin", "main"}},
		{"git", []string{"push", "--force-with-lease", "origin", "master"}},
		{"gh", []string{"pr", "create", "--base", "development"}},
		{"gh", []string{"pr", "create", "--title", "t"}},
		{"glab", []string{"mr", "create", "--title", "t"}},
		{"gh", []string{"pr", "review", "12", "--comment"}},
		{"glab", []string{"mr", "note", "12"}},
	}
	for _, tc := range blocked {
		if err := ValidatePRWorkflowCommand(tc.bin, tc.args); err == nil {
			t.Fatalf("expected error for blocked command: %s %v", tc.bin, tc.args)
		}
	}

	allowed := []struct {
		bin  string
		args []string
	}{
		{"gh", []string{"pr", "create", "--base", "development", "--title", "feat: x", "--body", "desc"}},
		{"glab", []string{"mr", "create", "--target-branch", "development", "--title", "feat: x", "--description", "desc", "--yes"}},
		{"gh", []string{"pr", "review", "12", "--comment", "--body", "summary LGTM"}},
		{"glab", []string{"mr", "note", "12", "--message", "summary LGTM"}},
		{"git", []string{"push", "-u", "origin", "feature/x"}},
	}
	for _, tc := range allowed {
		if err := ValidatePRWorkflowCommand(tc.bin, tc.args); err != nil {
			t.Fatalf("unexpected error for allowed command %s %v: %v", tc.bin, tc.args, err)
		}
	}
}

func TestDeriveTopicBranch(t *testing.T) {
	if got := DeriveTopicBranch("Add user login", "feat(auth): add user login", ""); got != "feature/add-user-login" {
		t.Fatalf("got %q", got)
	}
	if got := DeriveTopicBranch("Fix crash on startup", "", ""); got != "fix/fix-crash-on-startup" {
		t.Fatalf("got %q", got)
	}
	if got := DeriveTopicBranch("Clean up makefile", "chore: clean up makefile", ""); got != "chore/clean-up-makefile" {
		t.Fatalf("got %q", got)
	}
	if got := DeriveTopicBranch("Update CI workflow", "ci: update workflow", ""); got != "ci/update-workflow" {
		t.Fatalf("got %q", got)
	}
	if got := DeriveTopicBranch("Refactor engine loop", "", "refactor"); got != "refactor/refactor-engine-loop" {
		t.Fatalf("got %q", got)
	}
	if got := DeriveTopicBranch("i want you check https://github.com/can1357/oh-my-pi/releases and improve memory", "", ""); got != "feature/check-and-improve-memory" {
		t.Fatalf("expected URL and filler stripped, got %q", got)
	}
	if got := DeriveTopicBranch("i want you check https://github.com/can1357/oh-my-pi/releases", "feat(memory): add local session memory", ""); got != "feature/add-local-session-memory" {
		t.Fatalf("expected commitMsg subject to take precedence, got %q", got)
	}
}

func TestValidateApprovalCommentRejectsBareLGTM(t *testing.T) {
	for _, bad := range []string{"", "   ", "lgtm", "LGTM", "lgtm!", "LGTM."} {
		if err := ValidateApprovalComment(bad); err == nil {
			t.Fatalf("expected error for bare/empty approval comment %q", bad)
		}
	}
	good := "### Hasil Review\n- Diff bersih dan semua unit test lulus.\n\nLGTM"
	if err := ValidateApprovalComment(good); err != nil {
		t.Fatalf("expected valid approval comment to pass, got: %v", err)
	}
}

func TestEnsureBaseBranchOnOriginCreatesDevelopment(t *testing.T) {
	workDir, bareDir := initTestRepoWithBareOrigin(t, "")
	deps := &PRWorkflowDeps{}
	if err := ensureBaseBranchOnOrigin(context.Background(), workDir, "development", deps); err != nil {
		t.Fatalf("ensureBaseBranchOnOrigin failed: %v", err)
	}
	out, err := gitOut(bareDir, "branch", "--list", "development")
	if err != nil || !strings.Contains(out, "development") {
		t.Fatalf("expected development branch on bare origin, got %q (err=%v)", out, err)
	}
}

func TestPRWorkflowFallbackWhenCLIMissing(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, bareDir := initTestRepoWithBareOrigin(t, "")
	if err := os.WriteFile(filepath.Join(workDir, "feature.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "add feature file", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.lastVerifySummary = "- `go test ./...`: PASS"
	e.mu.Unlock()
	e.runFunc = func(_ context.Context, _ runner.Options, _ func(runner.Event)) (runner.Result, error) {
		return runner.Result{Response: "TITLE: feat(core): add feature file\n\n## Ringkasan Perubahan\nMenambah feature.txt.\n\n## Detail Teknis\n- `feature.txt`: file baru.\n\n## Catatan Deploy / Environment\nTidak ada.\n\n## Verifikasi\n- `go test ./...`: PASS"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		tgMsgs = append(tgMsgs, text)
		return nil
	})

	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) {
			return "", os.ErrNotExist
		},
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/repo.git\n", nil
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("RunPRWorkflow fallback failed: %v", err)
	}
	if !res.Fallback || res.CLIAvailable {
		t.Fatalf("expected Fallback=true, CLIAvailable=false, got %+v", res)
	}
	if res.LGTMPosted {
		t.Fatal("expected LGTMPosted=false on CLI fallback")
	}
	if !strings.HasPrefix(res.TopicBranch, "feature/") {
		t.Fatalf("expected feature/ topic branch, got %q", res.TopicBranch)
	}
	if out, err := gitOut(bareDir, "branch", "--list", res.TopicBranch); err != nil || !strings.Contains(out, res.TopicBranch) {
		t.Fatalf("expected topic branch pushed to bare origin, got %q (err=%v)", out, err)
	}
	if len(tgMsgs) != 1 || !strings.Contains(tgMsgs[0], "Manual PR/MR") {
		t.Fatalf("expected manual PR/MR Telegram notification, got %v", tgMsgs)
	}
	for _, sec := range []string{"## Ringkasan Perubahan", "## Detail Teknis", "## Catatan Deploy / Environment", "## Verifikasi"} {
		if !strings.Contains(res.Description, sec) {
			t.Fatalf("fallback description missing %q:\n%s", sec, res.Description)
		}
	}
}

func TestPRWorkflowGitHubHappyPath(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	if err := os.WriteFile(filepath.Join(workDir, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "implement app", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.lastVerifySummary = "- `go test ./...`: PASS"
	e.mu.Unlock()
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "GENERATE PR / MR") {
			return runner.Result{Response: "TITLE: feat(app): implement app\n\n## Ringkasan Perubahan\nMenambah app.go.\n\n## Detail Teknis\n- `app.go`: entry point.\n\n## Catatan Deploy / Environment\nTidak ada.\n\n## Verifikasi\n- `go test ./...`: PASS"}, nil
		}
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{Response: "No issues found."}, nil
		}
		return runner.Result{Response: "feat(app): implement app"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		tgMsgs = append(tgMsgs, text)
		return nil
	})

	var ghCalls []string
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "git@github.com:org/orbit.git\n", nil
			}
			if bin == "gh" {
				ghCalls = append(ghCalls, strings.Join(args, " "))
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/42\n", nil
				case "diff":
					return "diff --git a/app.go b/app.go\n+package main\n", nil
				case "review":
					return "comment posted", nil
				}
				return "", nil
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("RunPRWorkflow GitHub failed: %v", err)
	}
	if res.Platform != PlatformGitHub || res.PRURL != "https://github.com/org/orbit/pull/42" {
		t.Fatalf("unexpected PR result: %+v", res)
	}
	if !res.LGTMPosted || !res.TelegramSent || len(tgMsgs) != 1 {
		t.Fatalf("expected LGTMPosted=true and 1 Telegram notification, got res=%+v tgMsgs=%v", res, tgMsgs)
	}
	if !strings.Contains(tgMsgs[0], "LGTM (Ready for Human Review)") || !strings.Contains(tgMsgs[0], "https://github.com/org/orbit/pull/42") {
		t.Fatalf("unexpected Telegram ready message: %q", tgMsgs[0])
	}
	if len(ghCalls) == 0 {
		t.Fatal("expected gh calls recorded")
	}
}

func TestPRWorkflowGitLabHappyPath(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	if err := os.WriteFile(filepath.Join(workDir, "service.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "add service", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{Response: "No issues found."}, nil
		}
		return runner.Result{Response: "feat(svc): add service"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		tgMsgs = append(tgMsgs, text)
		return nil
	})

	var glabCalls []string
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://git.company.internal/team/orbit.git\n", nil
			}
			if bin == "glab" {
				glabCalls = append(glabCalls, strings.Join(args, " "))
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://git.company.internal/team/orbit/-/merge_requests/19\n", nil
				case "diff":
					return "diff --git a/service.go b/service.go\n+package main\n", nil
				case "note":
					return "note posted", nil
				}
				return "", nil
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("RunPRWorkflow GitLab failed: %v", err)
	}
	if res.Platform != PlatformGitLab || res.PRRef != "19" || !res.LGTMPosted || !res.TelegramSent {
		t.Fatalf("unexpected GitLab result: %+v", res)
	}
	if len(tgMsgs) != 1 || !strings.Contains(tgMsgs[0], "merge_requests/19") {
		t.Fatalf("unexpected Telegram message: %v", tgMsgs)
	}
	if len(glabCalls) < 4 {
		t.Fatalf("expected glab create/diff/note calls, got %v", glabCalls)
	}
}

func TestPRWorkflowReviewCommentBeforeFixLoop(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	if err := os.WriteFile(filepath.Join(workDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "add main", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	var mu sync.Mutex
	var timeline []string
	reviewRound := 0
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			reviewRound++
			if reviewRound == 1 {
				return runner.Result{Response: "- [CRITICAL] main.go:1 — missing main func"}, nil
			}
			return runner.Result{Response: "No issues found."}, nil
		}
		if strings.Contains(o.Prompt, "PR / MR REVIEW & CI FIX") {
			mu.Lock()
			timeline = append(timeline, "coder_fix")
			mu.Unlock()
			_ = os.WriteFile(filepath.Join(workDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
			return runner.Result{Response: "fixed"}, nil
		}
		return runner.Result{Response: "feat: add main"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		mu.Lock()
		timeline = append(timeline, "telegram_ready")
		tgMsgs = append(tgMsgs, text)
		mu.Unlock()
		return nil
	})

	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/orbit.git\n", nil
			}
			if bin == "gh" {
				if args[1] == "review" {
					mu.Lock()
					if strings.Contains(strings.Join(args, " "), "LGTM") {
						timeline = append(timeline, "lgtm_comment")
					} else {
						timeline = append(timeline, "issue_comment")
					}
					mu.Unlock()
					return "ok", nil
				}
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/8\n", nil
				case "diff":
					return "diff --git a/main.go b/main.go\n+package main\n", nil
				}
				return "", nil
			}
			if bin == "git" && len(args) >= 1 && args[0] == "push" && !strings.Contains(strings.Join(args, " "), "development") {
				mu.Lock()
				timeline = append(timeline, "git_push")
				mu.Unlock()
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("RunPRWorkflow failed: %v", err)
	}
	if !res.LGTMPosted || !res.TelegramSent || res.ReviewRounds != 2 || len(res.FixesApplied) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	wantOrder := []string{"issue_comment", "coder_fix", "git_push", "lgtm_comment", "telegram_ready"}
	idx := 0
	for _, ev := range timeline {
		if idx < len(wantOrder) && ev == wantOrder[idx] {
			idx++
		}
	}
	if idx != len(wantOrder) {
		t.Fatalf("expected timeline order %v, got %v", wantOrder, timeline)
	}
}

func TestPRWorkflowNeverPostsLGTMOrTelegramWhenUnclean(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	if err := os.WriteFile(filepath.Join(workDir, "bug.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.PRWorkflow.MaxReviewRounds = 2
	e := New(workDir, cfg)
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "fix bug", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{Response: "- [CRITICAL] bug.go:1 — unresolved bug"}, nil
		}
		return runner.Result{Response: "fix: attempt"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		tgMsgs = append(tgMsgs, text)
		return nil
	})

	lgtmPosted := false
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/orbit.git\n", nil
			}
			if bin == "gh" {
				if args[1] == "review" && strings.Contains(strings.Join(args, " "), "LGTM") {
					lgtmPosted = true
				}
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/9\n", nil
				case "diff":
					return "diff --git a/bug.go b/bug.go\n+package main\n", nil
				}
				return "", nil
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.LGTMPosted || lgtmPosted {
		t.Fatal("expected LGTM NOT posted when review findings remain")
	}
	if res.TelegramSent || len(tgMsgs) > 0 {
		t.Fatalf("expected NO Telegram notification without LGTM, got %v", tgMsgs)
	}
}

func TestLoopSkipsPRWorkflowWithoutOriginRemote(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir := initTestRepoP0(t) // No origin remote!

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "local task", 2)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "REVIEWER") || strings.Contains(o.Prompt, "Gate 2") {
			return runner.Result{Response: "VERDICT: APPROVE\nLooks good."}, nil
		}
		return runner.Result{Response: "done"}, nil
	}

	tgCalled := false
	e.SetTelegramNotifier(func(_ context.Context, _ string) error {
		tgCalled = true
		return nil
	})

	if err := e.loop(context.Background()); err != nil {
		t.Fatalf("loop failed: %v", err)
	}
	if tgCalled {
		t.Fatal("expected PR workflow & Telegram skipped when no origin remote exists")
	}
	summary := e.session().ReadDoc("SUMMARY.md")
	if !strings.Contains(summary, "Changes are **not committed**") {
		t.Fatalf("expected legacy SUMMARY.md footer when origin remote is absent, got:\n%s", summary)
	}
}

func TestClassifyCIOutputStructured(t *testing.T) {
	// GitHub: check names containing "error" or "fail" must not false-positive when status column is pass.
	ghPassWithScaryNames := "test-error-handling\tpass\t12s\thttps://github.com/org/repo/actions/runs/1\n" +
		"failover-integration\tpass\t8s\thttps://github.com/org/repo/actions/runs/2\n"
	if got := classifyCIOutput(PlatformGitHub, ghPassWithScaryNames, nil); got != CIPass {
		t.Fatalf("GitHub scary check names: got %q, want %q", got, CIPass)
	}
	if got := classifyCIOutput(PlatformGitHub, "build   pending   0\ntest   pass   4s\n", nil); got != CIPending {
		t.Fatalf("GitHub pending: got %q, want %q", got, CIPending)
	}
	if got := classifyCIOutput(PlatformGitHub, "build\tpass\t4s\nlint\tfail\t2s\n", errors.New("exit 1")); got != CIFail {
		t.Fatalf("GitHub fail: got %q, want %q", got, CIFail)
	}
	if got := classifyCIOutput(PlatformGitHub, "no checks reported on the 'feature/x' branch", errors.New("exit 1")); got != CINone {
		t.Fatalf("GitHub no checks: got %q, want %q", got, CINone)
	}

	// GitLab JSON: MR title/description containing "error", "fail", "canceled" must not override head_pipeline.status.
	glJSONPass := `{"title":"fix error on fail path","description":"Prevents canceled/fail/error regressions","head_pipeline":{"status":"success"}}`
	if got := classifyCIOutput(PlatformGitLab, glJSONPass, nil); got != CIPass {
		t.Fatalf("GitLab JSON pass: got %q, want %q", got, CIPass)
	}
	glJSONRunning := `{"title":"fix error","head_pipeline":{"status":"running"}}`
	if got := classifyCIOutput(PlatformGitLab, glJSONRunning, nil); got != CIPending {
		t.Fatalf("GitLab JSON running: got %q, want %q", got, CIPending)
	}
	glJSONFail := `{"title":"ok","pipeline":{"status":"failed"}}`
	if got := classifyCIOutput(PlatformGitLab, glJSONFail, nil); got != CIFail {
		t.Fatalf("GitLab JSON failed: got %q, want %q", got, CIFail)
	}

	// GitLab plain-text fallback: description after "--" containing "error"/"fail" must be ignored.
	glPlainPass := "title: fix error handling\nstate: opened\npipeline: #42 (success)\n--\nThis fixes error and fail cases.\n"
	if got := classifyCIOutput(PlatformGitLab, glPlainPass, nil); got != CIPass {
		t.Fatalf("GitLab plain-text pass: got %q, want %q", got, CIPass)
	}
}

func TestPRWorkflowCIPollingPendingToPass(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	wfDir := filepath.Join(workDir, ".github", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "ci.yml"), []byte("name: CI\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "add ci", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{Response: "No issues found."}, nil
		}
		return runner.Result{Response: "ci: add workflow"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		tgMsgs = append(tgMsgs, text)
		return nil
	})

	checkCalls := 0
	sleepCalls := 0
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		Sleep: func(_ context.Context, _ time.Duration) error {
			sleepCalls++
			return nil
		},
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/orbit.git\n", nil
			}
			if bin == "gh" {
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/51\n", nil
				case "diff":
					return "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n+name: CI\n", nil
				case "checks":
					checkCalls++
					if checkCalls < 3 {
						return "test-error-suite\tpending\t0\thttps://example.com\n", nil
					}
					return "test-error-suite\tpass\t10s\thttps://example.com\n", nil
				case "review":
					return "ok", nil
				}
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("RunPRWorkflow failed: %v", err)
	}
	if checkCalls != 3 || sleepCalls != 2 {
		t.Fatalf("expected 3 check polls and 2 sleeps, got checks=%d sleeps=%d", checkCalls, sleepCalls)
	}
	if res.CIStatus != CIPass || !res.LGTMPosted || !res.TelegramSent || len(tgMsgs) != 1 {
		t.Fatalf("expected CIPass + LGTM + Telegram, got res=%+v tg=%v", res, tgMsgs)
	}
}

func TestPRWorkflowCIFailThenFixThenPass(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	wfDir := filepath.Join(workDir, ".github", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "ci.yml"), []byte("name: CI\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "fix ci", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	var events []string
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{Response: "No issues found."}, nil
		}
		if strings.Contains(o.Prompt, "PR / MR REVIEW & CI FIX") {
			events = append(events, "coder_fix")
			_ = os.WriteFile(filepath.Join(workDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
			return runner.Result{Response: "fixed"}, nil
		}
		return runner.Result{Response: "feat: add main"}, nil
	}

	var tgMsgs []string
	e.SetTelegramNotifier(func(_ context.Context, text string) error {
		events = append(events, "telegram")
		tgMsgs = append(tgMsgs, text)
		return nil
	})

	checkCalls := 0
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/orbit.git\n", nil
			}
			if bin == "gh" {
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/52\n", nil
				case "diff":
					return "diff --git a/main.go b/main.go\n+package main\n", nil
				case "checks":
					checkCalls++
					if checkCalls == 1 {
						return "unit-tests\tfail\t5s\thttps://example.com\n", errors.New("exit 1")
					}
					return "unit-tests\tpass\t5s\thttps://example.com\n", nil
				case "review":
					if strings.Contains(strings.Join(args, " "), "LGTM") {
						events = append(events, "lgtm")
					} else {
						events = append(events, "issue_comment")
					}
					return "ok", nil
				}
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("RunPRWorkflow failed: %v", err)
	}
	if res.CIStatus != CIPass || !res.LGTMPosted || !res.TelegramSent || len(tgMsgs) != 1 || len(res.FixesApplied) != 1 {
		t.Fatalf("unexpected result: %+v events=%v", res, events)
	}
	want := []string{"issue_comment", "coder_fix", "lgtm", "telegram"}
	idx := 0
	for _, ev := range events {
		if idx < len(want) && ev == want[idx] {
			idx++
		}
	}
	if idx != len(want) {
		t.Fatalf("expected event order %v, got %v", want, events)
	}
}

func TestPRWorkflowCIPendingTimeoutNeverPostsLGTM(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	wfDir := filepath.Join(workDir, ".github", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "ci.yml"), []byte("name: CI\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.PRWorkflow.CIPollTimeoutSec = 1
	cfg.PRWorkflow.CIPollIntervalSec = 1
	e := New(workDir, cfg)
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "pending ci", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{Response: "No issues found."}, nil
		}
		return runner.Result{Response: "ci: test"}, nil
	}

	tgCalled := false
	e.SetTelegramNotifier(func(_ context.Context, _ string) error {
		tgCalled = true
		return nil
	})

	lgtmPosted := false
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		Sleep: func(_ context.Context, _ time.Duration) error {
			return context.DeadlineExceeded
		},
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/orbit.git\n", nil
			}
			if bin == "gh" {
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/53\n", nil
				case "diff":
					return "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n+name: CI\n", nil
				case "checks":
					return "unit-tests\tpending\t0\thttps://example.com\n", nil
				case "review":
					if strings.Contains(strings.Join(args, " "), "LGTM") {
						lgtmPosted = true
					}
					return "ok", nil
				}
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.CIStatus != CIPending {
		t.Fatalf("expected CIStatus=CIPending, got %q", res.CIStatus)
	}
	if res.LGTMPosted || lgtmPosted {
		t.Fatal("expected LGTM NOT posted when CI polling ends in CIPending")
	}
	if res.TelegramSent || tgCalled {
		t.Fatal("expected NO Telegram ready notification when CI is still pending")
	}
}

func TestPRWorkflowReviewAgentErrorPropagatesWithoutLGTM(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	workDir, _ := initTestRepoWithBareOrigin(t, "")
	if err := os.WriteFile(filepath.Join(workDir, "x.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(workDir, DefaultConfig())
	e.providerBin = "/bin/true"
	e.providerErr = nil
	t.Cleanup(e.Shutdown)
	s, err := NewSession(e.Repo(), "review error", 5)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()
	e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "CODE REVIEW") {
			return runner.Result{}, errors.New("reviewer quota exceeded")
		}
		return runner.Result{Response: "feat: add x"}, nil
	}

	tgCalled := false
	e.SetTelegramNotifier(func(_ context.Context, _ string) error {
		tgCalled = true
		return nil
	})

	lgtmPosted := false
	deps := &PRWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(ctx context.Context, dir, bin string, args ...string) (string, error) {
			if bin == "git" && len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" {
				return "https://github.com/org/orbit.git\n", nil
			}
			if bin == "gh" {
				switch args[1] {
				case "status":
					return "Logged in", nil
				case "create":
					return "https://github.com/org/orbit/pull/54\n", nil
				case "diff":
					return "diff --git a/x.go b/x.go\n+package main\n", nil
				case "review":
					if strings.Contains(strings.Join(args, " "), "LGTM") {
						lgtmPosted = true
					}
					return "ok", nil
				}
			}
			return runRealGit(ctx, dir, bin, args...)
		},
	}

	res, err := e.RunPRWorkflow(context.Background(), deps)
	if err == nil {
		t.Fatal("expected error when reviewPRDiff fails")
	}
	if res.LGTMPosted || lgtmPosted {
		t.Fatal("expected LGTM NOT posted when reviewPRDiff errors")
	}
	if res.TelegramSent || tgCalled {
		t.Fatal("expected NO Telegram ready notification when reviewPRDiff errors")
	}
}

func TestPRWorkflowFinalRoundCommentOmitsFixPromise(t *testing.T) {
	willFixComment := formatPRReviewIssueComment(1, "- [CRITICAL] a.go:1 — bug", CIFail, "FAIL", true)
	if !strings.Contains(willFixComment, "Menerapkan perbaikan") {
		t.Fatalf("expected fix action line when willFix=true:\n%s", willFixComment)
	}
	finalComment := formatPRReviewIssueComment(3, "- [CRITICAL] a.go:1 — bug", CIFail, "FAIL", false)
	if strings.Contains(finalComment, "Menerapkan perbaikan") {
		t.Fatalf("expected NO fix promise on final round:\n%s", finalComment)
	}
	if !strings.Contains(finalComment, "Batas iterasi review tercapai") {
		t.Fatalf("expected manual review notice on final round:\n%s", finalComment)
	}
}

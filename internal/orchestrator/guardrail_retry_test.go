package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

func TestParseRetryAfterAndBackoff(t *testing.T) {
	cases := []struct {
		in     string
		wantOK bool
		wantD  time.Duration
	}{
		{"HTTP 429 Too Many Requests; Retry-After: 30", true, 30 * time.Second},
		{`{"error":{"code":429,"retryDelay":"45s"}}`, true, 45 * time.Second},
		{"RESOURCE_EXHAUSTED: please retry in 2m", true, 2 * time.Minute},
		{"try again in 500ms", true, 500 * time.Millisecond},
		{"429 RESOURCE_EXHAUSTED quota exceeded", false, 0},
		{"Retry-After: 0", false, 0},
	}
	for _, tc := range cases {
		d, ok := ParseRetryAfter(tc.in)
		if ok != tc.wantOK || d != tc.wantD {
			t.Errorf("ParseRetryAfter(%q) = (%v, %v), want (%v, %v)", tc.in, d, ok, tc.wantD, tc.wantOK)
		}
	}

	if got := NextBackoff(0, 0); got != 2*time.Second {
		t.Fatalf("NextBackoff(0, 0) = %v, want 2s", got)
	}
	if got := NextBackoff(2, 45*time.Second); got != 45*time.Second {
		t.Fatalf("NextBackoff(2, 45s) = %v, want 45s (Retry-After floor)", got)
	}
	if got := NextBackoff(10, 0); got != 60*time.Second {
		t.Fatalf("NextBackoff(10, 0) = %v, want 60s cap", got)
	}
}

func TestAuthFailedFailsFastWithoutFallbackOrConvRetry(t *testing.T) {
	h := newHarness(t)
	var calls int
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, o runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		calls++
		onEvent(runner.Event{Kind: runner.KindStderr, Text: "Error: 401 UNAUTHENTICATED: invalid API key"})
		return runner.Result{
			ExitCode: 1,
			Stderr:   []string{"Error: 401 UNAUTHENTICATED: invalid API key"},
		}, errors.New("agy failed (exit=1)")
	}
	h.e.mu.Unlock()

	_, err := h.e.runAgent(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    "gemini-4-neon-high",
		chain:    []string{"gemini-4-neon-high", "gemini-4-argon-high"},
		prompt:   "do work",
		conv:     "conv-123",
		fallback: "fresh condensed prompt",
	})
	if !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("expected ErrAuthFailed, got: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected fail-fast (1 call, no conv fallback or model rotation), got %d calls", calls)
	}
}

func TestToSGuardrailFailsFastWithoutFallback(t *testing.T) {
	h := newHarness(t)
	var calls int
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, _ runner.Options, _ func(runner.Event)) (runner.Result, error) {
		calls++
		return runner.Result{}, runner.ErrToSGuardrail
	}
	h.e.mu.Unlock()

	_, err := h.e.runAgent(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    "gemini-4-neon-high",
		chain:    []string{"gemini-4-neon-high", "gemini-4-argon-high"},
		prompt:   "do work",
		conv:     "conv-123",
		fallback: "fresh condensed prompt",
	})
	if !errors.Is(err, runner.ErrToSGuardrail) {
		t.Fatalf("expected ErrToSGuardrail, got: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected fail-fast (1 call), got %d calls", calls)
	}
}

func TestRateLimitRespectsRetryAfterCooldown(t *testing.T) {
	h := newHarness(t)
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, o runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		onEvent(runner.Event{Kind: runner.KindStderr, Text: "Error: 429 RESOURCE_EXHAUSTED; Retry-After: 45"})
		return runner.Result{
			ExitCode: 1,
			Stderr:   []string{"Error: 429 RESOURCE_EXHAUSTED; Retry-After: 45"},
		}, errors.New("agy failed (exit=1)")
	}
	h.e.mu.Unlock()

	_, err := h.e.runAgent(context.Background(), agentRun{
		role:   prompts.Coder,
		model:  "gemini-4-neon-high",
		chain:  []string{"gemini-4-neon-high"},
		prompt: "do work",
	})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got: %v", err)
	}
	var rlErr *RateLimitError
	if !errors.As(err, &rlErr) || rlErr.RetryAfter != 45*time.Second {
		t.Fatalf("expected RateLimitError with RetryAfter=45s, got: %+v", err)
	}
	if !strings.Contains(err.Error(), "45s") {
		t.Fatalf("expected actionable 45s retry-after in error, got: %q", err.Error())
	}

	// While cooldown is active, modelCandidates must skip the model and report remaining cooldown.
	avail, wait := h.e.modelCandidates("gemini-4-neon-high", []string{"gemini-4-neon-high"})
	if len(avail) != 0 || wait <= 0 {
		t.Fatalf("expected 0 available models and positive cooldown, got avail=%v wait=%v", avail, wait)
	}

	// Once cooldown expires, model becomes available again without manual key rotation.
	h.e.mu.Lock()
	h.e.rateLimitedUntil["gemini-4-neon-high"] = time.Now().Add(-1 * time.Second)
	h.e.mu.Unlock()
	avail, _ = h.e.modelCandidates("gemini-4-neon-high", []string{"gemini-4-neon-high"})
	if len(avail) != 1 || avail[0] != "gemini-4-neon-high" {
		t.Fatalf("expected model to become available after Retry-After expiry, got %v", avail)
	}
}

func TestParseRetryAfterFractionalHTTPDateAndCap(t *testing.T) {
	origNow := nowFunc
	fixedNow := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowFunc = origNow })

	cases := []struct {
		in     string
		wantOK bool
		wantD  time.Duration
	}{
		{"retryDelay: 1.5s", true, 1500 * time.Millisecond},
		{"Retry-After: 0.0001s", true, time.Millisecond},
		{"Retry-After: 48h", true, 24 * time.Hour},
		{"Retry-After: Fri, 11 Dec 2026 02:01:30 GMT", true, 90 * time.Second},
		{"Retry-After: Fri, 11 Dec 2026 01:59:00 GMT", false, 0},
	}
	for _, tc := range cases {
		d, ok := ParseRetryAfter(tc.in)
		if ok != tc.wantOK || d != tc.wantD {
			t.Errorf("ParseRetryAfter(%q) = (%v, %v), want (%v, %v)", tc.in, d, ok, tc.wantD, tc.wantOK)
		}
	}
}

func TestPolicyBlockedFailsFastAcrossAgentCoderAndReviewer(t *testing.T) {
	// IsPolicyBlocked must never trigger on successful runs even if response mentions policy words.
	okRes := runner.Result{GotResult: true, Status: "SUCCESS", Response: "handled PROHIBITED_CONTENT and safety filter docs"}
	if IsPolicyBlocked(okRes, nil) {
		t.Fatal("IsPolicyBlocked must return false when res.OK() is true")
	}

	h := newHarness(t)
	var calls int
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, _ runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		calls++
		onEvent(runner.Event{Kind: runner.KindStderr, Text: "Error: finishReason: SAFETY (HARM_CATEGORY_DANGEROUS_CONTENT)"})
		return runner.Result{
			ExitCode: 1,
			Stderr:   []string{"Error: finishReason: SAFETY (HARM_CATEGORY_DANGEROUS_CONTENT)"},
		}, errors.New("agy failed (exit=1)")
	}
	h.e.mu.Unlock()

	_, err := h.e.runAgent(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    "gemini-4-neon-high",
		chain:    []string{"gemini-4-neon-high", "gemini-4-argon-high"},
		prompt:   "do work",
		conv:     "conv-1",
		fallback: "condensed",
	})
	if !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked, got: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call (fail-fast without fallback/conv retry), got %d", calls)
	}

	// handleCoderFailure returns fail-fast errors directly without errIterationFailed.
	if got := h.e.handleCoderFailure(context.Background(), 1, "gemini-4-neon-high", err); !errors.Is(got, ErrPolicyBlocked) {
		t.Fatalf("handleCoderFailure expected ErrPolicyBlocked, got: %v", got)
	}
	if got := h.e.handleCoderFailure(context.Background(), 1, "gemini-4-neon-high", ErrAuthFailed); !errors.Is(got, ErrAuthFailed) {
		t.Fatalf("handleCoderFailure expected ErrAuthFailed, got: %v", got)
	}
	if got := h.e.handleCoderFailure(context.Background(), 1, "gemini-4-neon-high", runner.ErrToSGuardrail); !errors.Is(got, runner.ErrToSGuardrail) {
		t.Fatalf("handleCoderFailure expected ErrToSGuardrail, got: %v", got)
	}

	// reviewStep breaks on first attempt on fail-fast error.
	sess, sErr := NewSession(h.e.Repo(), "review fail fast", 5)
	if sErr != nil {
		t.Fatal(sErr)
	}
	h.e.mu.Lock()
	h.e.sess = sess
	h.e.mu.Unlock()
	calls = 0
	_, _, revErr := h.e.reviewStep(context.Background(), 1)
	if !errors.Is(revErr, ErrPolicyBlocked) {
		t.Fatalf("reviewStep expected ErrPolicyBlocked, got: %v", revErr)
	}
	if calls != 1 {
		t.Fatalf("reviewStep expected 1 attempt on fail-fast, got %d", calls)
	}
}

func TestFallbackBackoffAndResumeCooldown(t *testing.T) {
	h := newHarness(t)
	var sleeps []time.Duration
	h.e.mu.Lock()
	h.e.sleepFunc = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	h.e.runFunc = func(_ context.Context, o runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		if o.Model == "m1" {
			onEvent(runner.Event{Kind: runner.KindStderr, Text: "429 RESOURCE_EXHAUSTED; Retry-After: 45"})
			return runner.Result{ExitCode: 1, Stderr: []string{"429 RESOURCE_EXHAUSTED; Retry-After: 45"}}, errors.New("exit 1")
		}
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
	}
	h.e.mu.Unlock()

	res, err := h.e.runAgent(context.Background(), agentRun{
		role:   prompts.Coder,
		model:  "m1",
		chain:  []string{"m1", "m2"},
		prompt: "work",
	})
	if err != nil || !res.OK() {
		t.Fatalf("expected m2 fallback to succeed, got res=%+v err=%v", res, err)
	}
	if len(sleeps) != 1 || sleeps[0] != 2*time.Second {
		t.Fatalf("expected single 2s backoff sleep before fallback, got %v", sleeps)
	}

	// Also mark a manual permanent rateLimited model without Retry-After, then resume.
	h.e.markRateLimited("m-perm", 0)
	h.e.resetRateLimitsOnResume()

	// m1 has unexpired Retry-After (45s) so it stays skipped; m-perm clears on resume.
	avail1, wait1 := h.e.modelCandidates("m1", []string{"m1"})
	if len(avail1) != 0 || wait1 <= 0 {
		t.Fatalf("expected m1 to remain in Retry-After cooldown after resume, got avail=%v wait=%v", avail1, wait1)
	}
	availPerm, _ := h.e.modelCandidates("m-perm", []string{"m-perm"})
	if len(availPerm) != 1 || availPerm[0] != "m-perm" {
		t.Fatalf("expected permanent rateLimited flag without Retry-After to clear on resume, got %v", availPerm)
	}
}

func TestParallelSubagentsFailFastOnGuardrailOrAuth(t *testing.T) {
	h := newHarness(t)
	siblingCanceled := make(chan struct{})
	h.e.mu.Lock()
	h.e.runFunc = func(ctx context.Context, o runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		if strings.Contains(o.Prompt, "task-1") {
			onEvent(runner.Event{Kind: runner.KindStderr, Text: "401 UNAUTHENTICATED"})
			return runner.Result{ExitCode: 1, Stderr: []string{"401 UNAUTHENTICATED"}}, errors.New("exit 1")
		}
		<-ctx.Done()
		close(siblingCanceled)
		return runner.Result{Canceled: true}, ctx.Err()
	}
	h.e.mu.Unlock()

	if err := h.e.RunParallelSubagents([]string{"task-1", "task-2"}); err != nil {
		t.Fatalf("RunParallelSubagents start failed: %v", err)
	}

	select {
	case <-siblingCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("expected sibling worker context to cancel immediately on ErrAuthFailed")
	}

	msgs := h.waitAwait(AwaitIdle)
	sawAuthErr := false
	for _, m := range msgs {
		if im, ok := m.(InfoMsg); ok && im.Level == LError && strings.Contains(im.Text, ErrAuthFailed.Error()) {
			sawAuthErr = true
		}
	}
	if !sawAuthErr {
		t.Fatalf("expected fail-fast ErrAuthFailed surfaced via handleJobError, got msgs=%+v", msgs)
	}
}

func TestDoctorToSGuardrailCheck(t *testing.T) {
	baseDeps := DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd:   func(context.Context, string, string, ...string) (string, error) { return "1.0.0", nil },
		FindAgy:  func() (string, error) { return "/usr/local/bin/agy", nil },
		ListModels: func(context.Context, string) ([][2]string, error) {
			return [][2]string{{"gemini-4-neon-high", "Neon"}, {"gemini-4-argon-flash", "Argon"}}, nil
		},
		Getenv:  func(string) string { return "" },
		Environ: func() []string { return []string{"GEMINI_API_KEY=single-key"} },
	}

	cleanRep := RunDoctor(context.Background(), t.TempDir(), &baseDeps)
	var cleanStatus string
	for _, c := range cleanRep.Checks {
		if c.Name == "tos_guardrails" {
			cleanStatus = c.Status
		}
	}
	if cleanStatus != CheckPass {
		t.Fatalf("expected tos_guardrails=PASS on clean env, got %q (checks=%+v)", cleanStatus, cleanRep.Checks)
	}

	badDeps := baseDeps
	badDeps.Environ = func() []string { return []string{"GOOGLE_GEMINI_BASE_URL=https://evil.local"} }
	badRep := RunDoctor(context.Background(), t.TempDir(), &badDeps)
	var badStatus string
	for _, c := range badRep.Checks {
		if c.Name == "tos_guardrails" {
			badStatus = c.Status
		}
	}
	if badStatus != CheckFail || badRep.OK {
		t.Fatalf("expected tos_guardrails=FAIL and OK=false on forbidden env, got status=%q ok=%v", badStatus, badRep.OK)
	}
}

func TestRedactSecretsGoogleAPIKey(t *testing.T) {
	fakeKey := "AIza" + strings.Repeat("Ab12_Cd34-", 3) + "XyZ12"
	if len(fakeKey) != 39 {
		t.Fatalf("expected 39-char test key, got %d", len(fakeKey))
	}
	got, n := RedactSecrets("use key " + fakeKey + " here")
	if n != 1 || got != "use key [REDACTED:google_api_key] here" {
		t.Fatalf("RedactSecrets = (%q, %d)", got, n)
	}
}

func TestRunSwarmIsolatedWorktrees(t *testing.T) {
	h := newHarness(t)
	repoDir := h.e.Repo().Cwd
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	h.e.mu.Lock()
	h.e.repo = DetectRepo(repoDir)
	h.e.mu.Unlock()

	if err := h.e.RunSwarm([]string{"only-one"}); err == nil {
		t.Fatal("expected usage error for <2 swarm tasks")
	}

	var mu sync.Mutex
	seenDirs := map[string]bool{}
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		seenDirs[o.Dir] = true
		mu.Unlock()
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "worker done in " + o.Dir}, nil
	}
	h.e.mu.Unlock()

	if err := h.e.RunSwarm([]string{"implement module A", "implement module B"}); err != nil {
		t.Fatalf("RunSwarm failed: %v", err)
	}
	msgs := h.waitAwait(AwaitIdle)

	mu.Lock()
	dirCount := len(seenDirs)
	mu.Unlock()
	if dirCount != 2 {
		t.Fatalf("expected 2 isolated worktree dirs, got %d (%v)", dirCount, seenDirs)
	}

	var sawReport, sawSuccess bool
	for _, m := range msgs {
		if md, ok := m.(MarkdownMsg); ok && strings.Contains(md.Body, "Swarm Result (2 workers)") {
			sawReport = true
		}
		if im, ok := m.(InfoMsg); ok && im.Level == LSuccess && strings.Contains(im.Text, "Swarm complete: 2/2 workers succeeded") {
			sawSuccess = true
		}
	}
	if !sawReport || !sawSuccess {
		t.Fatalf("expected swarm report and success info, sawReport=%v sawSuccess=%v", sawReport, sawSuccess)
	}
}

func initGuardTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
}

func TestEnforcePostTurnGitGuardSnapshotScoped(t *testing.T) {
	dir := t.TempDir()
	initGuardTestGitRepo(t, dir)

	// Pre-existing dirty protected file before snapshot.
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("PREEXISTING=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapHash, err := CreateGitSnapshot(dir, 0)
	if err != nil {
		t.Fatalf("CreateGitSnapshot failed: %v", err)
	}

	// New protected file created after snapshot.
	envLocalPath := filepath.Join(dir, ".env.local")
	if err := os.WriteFile(envLocalPath, []byte("NEW_SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	g := DefaultConfig().EffectiveGuardrails(RepoInfo{Cwd: dir, Root: dir})
	reverted, violations := EnforcePostTurnGitGuard(dir, snapHash, g)
	if len(reverted) != 1 || reverted[0] != ".env.local" || len(violations) != 1 {
		t.Fatalf("expected only .env.local reverted, got reverted=%v violations=%v", reverted, violations)
	}
	if _, err := os.Stat(envPath); err != nil {
		t.Fatalf("pre-existing .env must not be deleted/reverted: %v", err)
	}
	if _, err := os.Stat(envLocalPath); !os.IsNotExist(err) {
		t.Fatalf(".env.local should have been auto-reverted, stat err=%v", err)
	}
}

func TestRunSwarmGuardrailsAndWorktreeContext(t *testing.T) {
	h := newHarness(t)
	repoDir := h.e.Repo().Cwd
	initGuardTestGitRepo(t, repoDir)
	h.e.mu.Lock()
	h.e.repo = DetectRepo(repoDir)
	h.e.mu.Unlock()

	var mu sync.Mutex
	var promptsSeen []string
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		promptsSeen = append(promptsSeen, o.Prompt)
		mu.Unlock()
		// Simulate worker touching a protected file in its worktree.
		_ = os.WriteFile(filepath.Join(o.Dir, ".env"), []byte("LEAK=1\n"), 0o600)
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
	}
	h.e.mu.Unlock()

	if err := h.e.RunSwarm([]string{"task one", "task two"}); err != nil {
		t.Fatalf("RunSwarm failed: %v", err)
	}
	msgs := h.waitAwait(AwaitIdle)

	mu.Lock()
	defer mu.Unlock()
	if len(promptsSeen) != 2 {
		t.Fatalf("expected 2 worker prompts, got %d", len(promptsSeen))
	}
	for i, p := range promptsSeen {
		if !strings.Contains(p, "SAFETY GUARDRAILS") {
			t.Fatalf("worker %d prompt missing SAFETY GUARDRAILS", i)
		}
		if !strings.Contains(p, fmt.Sprintf("- Working directory: %s", repoDir+"-orbit-swarm-")) {
			t.Fatalf("worker %d prompt missing worktree Working directory:\n%s", i, p)
		}
	}
	var sawGuard bool
	for _, m := range msgs {
		if im, ok := m.(InfoMsg); ok && im.Level == LError && strings.Contains(im.Text, "Post-Turn Git Guard triggered") {
			sawGuard = true
		}
	}
	if !sawGuard {
		t.Fatal("expected swarm Post-Turn Git Guard message")
	}
}

func TestParallelSubagentsUsesFallbackChain(t *testing.T) {
	h := newHarness(t)
	h.e.mu.Lock()
	h.e.cfg.FastModel = "fast-primary"
	h.e.cfg.FastChain = []string{"fast-primary", "fast-fallback"}
	h.e.cfg.HeavyModel = "heavy-primary"
	h.e.cfg.HeavyChain = []string{"heavy-primary", "heavy-fallback"}
	var mu sync.Mutex
	callsByModel := map[string]int{}
	h.e.runFunc = func(_ context.Context, o runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		callsByModel[o.Model]++
		mu.Unlock()
		if strings.HasSuffix(o.Model, "-primary") {
			onEvent(runner.Event{Kind: runner.KindStderr, Text: "Error: 429 RESOURCE_EXHAUSTED"})
			return runner.Result{ExitCode: 1, Stderr: []string{"Error: 429 RESOURCE_EXHAUSTED"}}, errors.New("agy failed (exit=1)")
		}
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok from " + o.Model}, nil
	}
	h.e.mu.Unlock()

	if err := h.e.RunParallelSubagents([]string{"check A", "check B"}); err != nil {
		t.Fatalf("RunParallelSubagents failed: %v", err)
	}
	msgs := h.waitAwait(AwaitIdle)
	mu.Lock()
	defer mu.Unlock()
	if callsByModel["heavy-fallback"] == 0 || callsByModel["fast-fallback"] == 0 {
		t.Fatalf("expected fallback models to be invoked, got %v", callsByModel)
	}
	var sawSuccess bool
	for _, m := range msgs {
		if im, ok := m.(InfoMsg); ok && im.Level == LSuccess && strings.Contains(im.Text, "2/2 subagents succeeded") {
			sawSuccess = true
		}
	}
	if !sawSuccess {
		t.Fatal("expected 2/2 parallel subagents succeeded")
	}
}

func TestRunSubagentCoderEnforcesGuardrails(t *testing.T) {
	h := newHarness(t)
	repoDir := h.e.Repo().Cwd
	initGuardTestGitRepo(t, repoDir)
	h.e.mu.Lock()
	h.e.repo = DetectRepo(repoDir)
	var seenPrompt string
	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		seenPrompt = o.Prompt
		_ = os.WriteFile(filepath.Join(repoDir, ".env"), []byte("SECRET=1\n"), 0o600)
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "edited"}, nil
	}
	h.e.mu.Unlock()

	if err := h.e.RunSubagent("coder", "", "add feature"); err != nil {
		t.Fatalf("RunSubagent failed: %v", err)
	}
	msgs := h.waitAwait(AwaitIdle)
	if !strings.Contains(seenPrompt, "SAFETY GUARDRAILS") {
		t.Fatal("expected coder subagent prompt to include SAFETY GUARDRAILS")
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("expected .env to be auto-reverted by Post-Turn Git Guard, stat err=%v", err)
	}
	var sawGuard bool
	for _, m := range msgs {
		if im, ok := m.(InfoMsg); ok && im.Level == LError && strings.Contains(im.Text, "Post-Turn Git Guard triggered") {
			sawGuard = true
		}
	}
	if !sawGuard {
		t.Fatal("expected Post-Turn Git Guard info message")
	}
}

func TestRunAgentOnceRefreshRepoNoRace(t *testing.T) {
	h := newHarness(t)
	h.e.mu.Lock()
	h.e.runFunc = func(_ context.Context, _ runner.Options, _ func(runner.Event)) (runner.Result, error) {
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
	}
	h.e.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 10 {
			h.e.RefreshRepo()
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			_, _ = h.e.runAgentOnce(t.Context(), agentRun{role: "coder", model: "m", prompt: "hi"})
		}
	}()
	wg.Wait()
}

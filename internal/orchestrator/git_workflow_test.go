package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Orbit Test")
	run("config", "user.email", "orbit-test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "chore: init")
	return dir
}

func makeFakeAgyScript(t *testing.T, response string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-agy")
	escaped := strings.ReplaceAll(response, `'`, `'\''`)
	script := "#!/bin/sh\n" +
		`echo '{"event":"init","conversation_id":"conv-gw-1"}'` + "\n" +
		`echo '{"event":"result","result":{"conversation_id":"conv-gw-1","status":"SUCCESS","response":"` + escaped + `","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}'` + "\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseReviewAndCommitArgs(t *testing.T) {
	// Valid review args
	cases := []struct {
		args     []string
		wantKind ReviewTargetKind
		wantRef  string
	}{
		{nil, ReviewWorking, ""},
		{[]string{"working"}, ReviewWorking, ""},
		{[]string{"staged"}, ReviewStaged, ""},
		{[]string{"--staged"}, ReviewStaged, ""},
		{[]string{"branch"}, ReviewBranch, ""},
		{[]string{"branch", "main"}, ReviewBranch, "main"},
		{[]string{"pr", "42"}, ReviewPR, "42"},
		{[]string{"mr", "99"}, ReviewMR, "99"},
	}
	for _, tc := range cases {
		got, err := ParseReviewArgs(tc.args)
		if err != nil {
			t.Fatalf("ParseReviewArgs(%v) unexpected error: %v", tc.args, err)
		}
		if got.Kind != tc.wantKind || got.Ref != tc.wantRef {
			t.Fatalf("ParseReviewArgs(%v) = %+v, want kind=%s ref=%s", tc.args, got, tc.wantKind, tc.wantRef)
		}
	}

	// Invalid review args (including flag injection)
	badReview := [][]string{
		{"unknown"},
		{"pr"},
		{"mr"},
		{"branch", "--upload-pack=evil"},
		{"pr", "-flag"},
		{"mr", "--help"},
		{"staged", "extra"},
	}
	for _, args := range badReview {
		if _, err := ParseReviewArgs(args); err == nil {
			t.Fatalf("ParseReviewArgs(%v) expected error, got nil", args)
		}
	}

	// Valid commit args
	co, err := ParseCommitArgs([]string{"--all", "-m", "feat: add all"})
	if err != nil || !co.All || co.Message != "feat: add all" {
		t.Fatalf("ParseCommitArgs(--all -m) = %+v, err=%v", co, err)
	}
	co, err = ParseCommitArgs([]string{"--agent-only"})
	if err != nil || !co.AgentOnly {
		t.Fatalf("ParseCommitArgs(--agent-only) = %+v, err=%v", co, err)
	}
	co, err = ParseCommitArgs([]string{"a.go", "b.go"})
	if err != nil || len(co.Paths) != 2 || co.Paths[0] != "a.go" {
		t.Fatalf("ParseCommitArgs(paths) = %+v, err=%v", co, err)
	}

	// Invalid commit args
	badCommit := [][]string{
		{"--all", "--agent-only"},
		{"--all", "a.go"},
		{"--agent-only", "a.go"},
		{"-m"},
		{"--unknown-flag"},
	}
	for _, args := range badCommit {
		if _, err := ParseCommitArgs(args); err == nil {
			t.Fatalf("ParseCommitArgs(%v) expected error, got nil", args)
		}
	}
}

func TestCollectReviewDiffAndSecretRedaction(t *testing.T) {
	dir := initTestGitRepo(t)
	ctx := context.Background()

	// Empty working tree -> ErrNoDiff
	if _, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewWorking}, false, nil); !errors.Is(err, ErrNoDiff) {
		t.Fatalf("expected ErrNoDiff on clean repo, got %v", err)
	}

	// Working tree with secret
	secretFile := filepath.Join(dir, "config.go")
	if err := os.WriteFile(secretFile, []byte("package main\nconst tok = \"ghp_1234567890abcdefghij123456\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewWorking}, false, nil)
	if err != nil {
		t.Fatalf("CollectReviewDiff(working) failed: %v", err)
	}
	if res.RedactedCount == 0 || strings.Contains(res.Diff, "ghp_1234567890") || !strings.Contains(res.Diff, "[REDACTED:") {
		t.Fatalf("expected secret redaction in working diff, got count=%d diff=%s", res.RedactedCount, res.Diff)
	}

	// Staged diff
	cmd := exec.Command("git", "add", "config.go")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v\n%s", err, out)
	}
	stagedRes, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewStaged}, false, nil)
	if err != nil {
		t.Fatalf("CollectReviewDiff(staged) failed: %v", err)
	}
	if !strings.Contains(stagedRes.Diff, "config.go") || stagedRes.RedactedCount == 0 {
		t.Fatalf("unexpected staged diff result: %+v", stagedRes)
	}

	// Commit staged file and test branch diff against feature branch
	cmd = exec.Command("git", "checkout", "-b", "feat/review-test")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout -b failed: %v\n%s", err, out)
	}
	cmd = exec.Command("git", "commit", "-m", "feat: add config")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}
	branchRes, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewBranch, Ref: "main"}, false, nil)
	if err != nil {
		t.Fatalf("CollectReviewDiff(branch) failed: %v", err)
	}
	if !strings.Contains(branchRes.Diff, "config.go") {
		t.Fatalf("expected config.go in branch diff, got:\n%s", branchRes.Diff)
	}

	// PR / MR with missing gh/glab CLI
	missingDeps := &GitWorkflowDeps{
		LookPath: func(file string) (string, error) {
			return "", errors.New("executable file not found in $PATH")
		},
	}
	if _, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewPR, Ref: "12"}, false, missingDeps); err == nil || !strings.Contains(err.Error(), "gh") {
		t.Fatalf("expected clear gh missing error, got %v", err)
	}
	if _, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewMR, Ref: "34"}, false, missingDeps); err == nil || !strings.Contains(err.Error(), "glab") {
		t.Fatalf("expected clear glab missing error, got %v", err)
	}

	// PR / MR with stubbed gh/glab
	okDeps := &GitWorkflowDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		RunCmd: func(_ context.Context, _ string, bin string, args ...string) (string, error) {
			return "diff --git a/pr.go b/pr.go\n+const k = \"sk-ant-api03-1234567890abcdef1234567890abcdef\"\n", nil
		},
	}
	prRes, err := CollectReviewDiff(ctx, dir, ReviewTarget{Kind: ReviewPR, Ref: "12"}, false, okDeps)
	if err != nil {
		t.Fatalf("CollectReviewDiff(pr) failed: %v", err)
	}
	if prRes.RedactedCount == 0 || !strings.Contains(prRes.Diff, "[REDACTED:") {
		t.Fatalf("expected redacted PR diff, got %+v", prRes)
	}
}

func TestParseReviewFindingsAndFormat(t *testing.T) {
	md := strings.Join([]string{
		"- [CRITICAL] internal/auth/jwt.go:42 — missing token expiry validation",
		"- [WARN] cmd/orbit/main.go:10 - unused flag variable",
		"* [NIT] README.md — fix typo",
		"Summary: 1 critical, 1 warn, 1 nit.",
	}, "\n")
	findings := ParseReviewFindings(md)
	if len(findings) != 3 {
		t.Fatalf("expected 3 findings, got %d: %+v", len(findings), findings)
	}
	if findings[0].Severity != "CRITICAL" || findings[0].File != "internal/auth/jwt.go" || findings[0].Line != "42" {
		t.Fatalf("unexpected finding[0]: %+v", findings[0])
	}
	if findings[1].Severity != "WARN" || findings[1].File != "cmd/orbit/main.go" || findings[1].Line != "10" {
		t.Fatalf("unexpected finding[1]: %+v", findings[1])
	}
	if findings[2].Severity != "NIT" || findings[2].File != "README.md" {
		t.Fatalf("unexpected finding[2]: %+v", findings[2])
	}

	formatted := FormatReviewReportMarkdown(ReviewReport{
		Target:        ReviewTarget{Kind: ReviewStaged},
		RedactedCount: 2,
		RawMarkdown:   md,
	})
	if !strings.Contains(formatted, "Code Review (staged changes)") || !strings.Contains(formatted, "Redacted 2 potential secret") {
		t.Fatalf("unexpected formatted markdown:\n%s", formatted)
	}
}

func TestPrepareAndExecuteCommitSelectiveStaging(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	dir := initTestGitRepo(t)
	// Human pre-existing dirty file before session snapshot
	humanFile := filepath.Join(dir, "human.txt")
	if err := os.WriteFile(humanFile, []byte("human work in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Capture session snapshot
	snapHash, err := CreateGitSnapshot(dir, 1)
	if err != nil {
		t.Fatalf("CreateGitSnapshot failed: %v", err)
	}

	// Agent creates/edits a file after snapshot
	agentFile := filepath.Join(dir, "agent.go")
	if err := os.WriteFile(agentFile, []byte("package main\nfunc Agent() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.AgyBin = makeFakeAgyScript(t, "feat(agent): add Agent helper")
	eng := New(dir, cfg)
	sess, err := NewSession(eng.Repo(), "test commit", 3)
	if err != nil {
		t.Fatal(err)
	}
	sess.RecordSnapshot(SnapshotMeta{Iter: 1, Hash: snapHash})
	eng.mu.Lock()
	eng.sess = sess
	eng.mu.Unlock()

	ctx := context.Background()
	plan, err := eng.PrepareCommit(ctx, CommitOptions{}, true)
	if err != nil {
		t.Fatalf("PrepareCommit(default) failed: %v", err)
	}
	if plan.Source != "agent" || len(plan.Files) != 1 || plan.Files[0] != "agent.go" {
		t.Fatalf("expected agent-only selection [agent.go], got %+v", plan)
	}
	if plan.Message != "feat(agent): add Agent helper" {
		t.Fatalf("unexpected commit message: %q", plan.Message)
	}

	res, err := eng.ExecuteCommit(plan)
	if err != nil {
		t.Fatalf("ExecuteCommit failed: %v", err)
	}
	if res.Hash == "" || len(res.Files) != 1 || res.Files[0] != "agent.go" {
		t.Fatalf("unexpected commit result: %+v", res)
	}

	// human.txt must remain uncommitted in working tree
	remaining := GitChangedFiles(dir)
	if len(remaining) != 1 || remaining[0].Path != "human.txt" {
		t.Fatalf("expected only human.txt remaining dirty, got %+v", remaining)
	}

	// --all should pick up human.txt
	allPlan, err := eng.PrepareCommit(ctx, CommitOptions{All: true, Message: "chore: save human wip"}, true)
	if err != nil {
		t.Fatalf("PrepareCommit(--all) failed: %v", err)
	}
	if allPlan.Source != "all" || len(allPlan.Files) != 1 || allPlan.Files[0] != "human.txt" {
		t.Fatalf("expected human.txt with --all, got %+v", allPlan)
	}
}

func TestCommitProtectedPathsBlocked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	dir := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=12345678\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets", "k"), []byte("topsecret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "db", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "db", "migrations", "001.sql"), []byte("CREATE TABLE t(id int);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "safe.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.ProtectedPaths = append(cfg.ProtectedPaths, "**/migrations/**")
	cfg.AgyBin = "/usr/bin/true"
	eng := New(dir, cfg)
	ctx := context.Background()

	// Explicit protected path, traversal, repo root ".", parent dir "db", and glob ".en*"
	// must all fail with ErrProtectedPathBlocked in both PrepareCommit and ExecuteCommit.
	blockedPaths := []string{
		".env",
		"foo/../secrets/k",
		".",
		"db",
		"db/migrations",
		".en*",
	}
	for _, p := range blockedPaths {
		if _, err := eng.PrepareCommit(ctx, CommitOptions{Paths: []string{p}, Message: "bad"}, true); !errors.Is(err, ErrProtectedPathBlocked) {
			t.Fatalf("PrepareCommit(%q): expected ErrProtectedPathBlocked, got %v", p, err)
		}
		if _, err := eng.ExecuteCommit(CommitPlan{Files: []string{p}, Message: "bad"}); !errors.Is(err, ErrProtectedPathBlocked) {
			t.Fatalf("ExecuteCommit(%q): expected ErrProtectedPathBlocked, got %v", p, err)
		}
	}

	// Git pathspec magic must also be rejected.
	for _, magic := range []string{":(glob)*", ":(top)secrets/*"} {
		if _, err := eng.PrepareCommit(ctx, CommitOptions{Paths: []string{magic}, Message: "bad"}, true); err == nil {
			t.Fatalf("PrepareCommit(%q): expected error for git pathspec magic, got nil", magic)
		}
		if _, err := eng.ExecuteCommit(CommitPlan{Files: []string{magic}, Message: "bad"}); err == nil {
			t.Fatalf("ExecuteCommit(%q): expected error for git pathspec magic, got nil", magic)
		}
	}

	// --all excludes all protected files into ExcludedProtected and keeps safe.go
	plan, err := eng.PrepareCommit(ctx, CommitOptions{All: true, Message: "feat: add safe"}, true)
	if err != nil {
		t.Fatalf("PrepareCommit(--all) failed: %v", err)
	}
	if len(plan.Files) != 1 || plan.Files[0] != "safe.go" {
		t.Fatalf("expected only [safe.go], got %+v", plan.Files)
	}
	if len(plan.ExcludedProtected) != 3 {
		t.Fatalf("expected 3 excluded protected files (.env, db/migrations/001.sql, secrets/k), got %+v", plan.ExcludedProtected)
	}
	if _, err := eng.ExecuteCommit(plan); err != nil {
		t.Fatalf("ExecuteCommit(safe) failed: %v", err)
	}
}

func TestScanDiffSecrets(t *testing.T) {
	antKey := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz123456"
	awsKey := "AKIAIOSFODNN7EXAMPLE"
	ghKey := "ghp_1234567890abcdefghijklmnopqrstuv"
	deletedKey := "ghp_deleted99999999999999999999999999"

	diff := strings.Join([]string{
		"diff --git a/cfg.go b/cfg.go",
		"index 1111111..2222222 100644",
		"--- a/cfg.go",
		"+++ b/cfg.go",
		"@@ -10,4 +10,7 @@ package main",
		" var ok = \"clean\"",
		"-var oldTok = \"" + deletedKey + "\"",
		"+var cleanLine = 42",
		"+var ant = \"" + antKey + "\"",
		"+var aws = \"" + awsKey + "\"",
		"+var gh = \"" + ghKey + "\"",
		"diff --git a/key.pem b/key.pem",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/key.pem",
		"@@ -0,0 +1,2 @@",
		"+-----BEGIN RSA PRIVATE KEY-----",
		"+MIIEowIBAAKCAQEA0123456789",
	}, "\n")

	findings := ScanDiffSecrets(diff)
	if len(findings) != 4 {
		t.Fatalf("expected 4 findings, got %d: %+v", len(findings), findings)
	}

	want := []struct {
		file string
		line int
		rule string
	}{
		{"cfg.go", 12, "anthropic_key"},
		{"cfg.go", 13, "aws_key"},
		{"cfg.go", 14, "github_token"},
		{"key.pem", 1, "private_key"},
	}
	for i, w := range want {
		f := findings[i]
		if f.File != w.file || f.Line != w.line || f.Rule != w.rule {
			t.Errorf("finding[%d] = %+v, want file=%s line=%d rule=%s", i, f, w.file, w.line, w.rule)
		}
		for _, raw := range []string{antKey, awsKey, ghKey, deletedKey} {
			if strings.Contains(f.Preview, raw) {
				t.Errorf("finding[%d].Preview leaked raw secret %q: %q", i, raw, f.Preview)
			}
		}
		if f.Preview == "" {
			t.Errorf("finding[%d].Preview is empty", i)
		}
	}
}

func TestScanRepoDiffSecrets(t *testing.T) {
	dir := initTestGitRepo(t)
	ctx := context.Background()

	gitStatus := func() string {
		t.Helper()
		cmd := exec.Command("git", "status", "--porcelain")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git status failed: %v\n%s", err, out)
		}
		return string(out)
	}

	// Clean repo returns 0 findings.
	if f, err := ScanRepoDiffSecrets(ctx, dir, false); err != nil || len(f) != 0 {
		t.Fatalf("clean working scan = (%+v, %v), want empty nil", f, err)
	}
	if f, err := ScanRepoDiffSecrets(ctx, dir, true); err != nil || len(f) != 0 {
		t.Fatalf("clean staged scan = (%+v, %v), want empty nil", f, err)
	}

	// Add untracked file with secret and stage a clean file.
	ghKey := "ghp_1234567890abcdefghijklmnopqrstuv"
	if err := os.WriteFile(filepath.Join(dir, "leak.txt"), []byte("tok="+ghKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clean.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", "clean.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v\n%s", err, out)
	}

	beforeStatus := gitStatus()

	// Working scan detects untracked secret; staged scan is clean.
	workFindings, err := ScanRepoDiffSecrets(ctx, dir, false)
	if err != nil || len(workFindings) != 1 || workFindings[0].File != "leak.txt" || workFindings[0].Rule != "github_token" {
		t.Fatalf("working scan = (%+v, %v), want 1 finding in leak.txt", workFindings, err)
	}
	stagedFindings, err := ScanRepoDiffSecrets(ctx, dir, true)
	if err != nil || len(stagedFindings) != 0 {
		t.Fatalf("staged scan with only clean.txt staged = (%+v, %v), want 0", stagedFindings, err)
	}
	if afterStatus := gitStatus(); afterStatus != beforeStatus {
		t.Fatalf("ScanRepoDiffSecrets mutated repo status:\nbefore:\n%s\nafter:\n%s", beforeStatus, afterStatus)
	}

	// Stage leak.txt -> staged scan now detects it.
	cmd = exec.Command("git", "add", "leak.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add leak.txt failed: %v\n%s", err, out)
	}
	beforeStatus = gitStatus()
	stagedFindings, err = ScanRepoDiffSecrets(ctx, dir, true)
	if err != nil || len(stagedFindings) != 1 || stagedFindings[0].File != "leak.txt" {
		t.Fatalf("staged scan after staging leak.txt = (%+v, %v), want 1 finding", stagedFindings, err)
	}
	if afterStatus := gitStatus(); afterStatus != beforeStatus {
		t.Fatalf("ScanRepoDiffSecrets mutated repo status:\nbefore:\n%s\nafter:\n%s", beforeStatus, afterStatus)
	}
}

func TestPrepareCommitSecretGuardAndOverride(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	dir := initTestGitRepo(t)
	ghKey := "ghp_1234567890abcdefghijklmnopqrstuv"
	if err := os.WriteFile(filepath.Join(dir, "config.go"), []byte("package main\nconst k = \""+ghKey+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	opts, err := ParseCommitArgs([]string{"--all", "--allow-secrets", "-m", "chore: test"})
	if err != nil {
		t.Fatalf("ParseCommitArgs failed: %v", err)
	}
	if !opts.All || !opts.AllowSecrets || opts.Message != "chore: test" {
		t.Fatalf("unexpected ParseCommitArgs result: %+v", opts)
	}

	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	eng := New(dir, cfg)
	t.Cleanup(eng.Shutdown)

	ctx := context.Background()

	// Without AllowSecrets: PrepareCommit aborts with ErrSecretsDetected.
	blockedOpts := opts
	blockedOpts.AllowSecrets = false
	if _, err := eng.PrepareCommit(ctx, blockedOpts, true); !errors.Is(err, ErrSecretsDetected) {
		t.Fatalf("PrepareCommit without AllowSecrets = %v, want ErrSecretsDetected", err)
	} else if !strings.Contains(err.Error(), "config.go:2") || !strings.Contains(err.Error(), "github_token") || strings.Contains(err.Error(), ghKey) {
		t.Fatalf("unexpected ErrSecretsDetected message: %v", err)
	}

	// With AllowSecrets: succeeds, emits LWarn InfoMsg, populates SecretWarnings, and commits cleanly.
	plan, err := eng.PrepareCommit(ctx, opts, true)
	if err != nil {
		t.Fatalf("PrepareCommit with AllowSecrets failed: %v", err)
	}
	if len(plan.SecretWarnings) != 1 || plan.SecretWarnings[0].File != "config.go" {
		t.Fatalf("expected 1 SecretWarning for config.go, got %+v", plan.SecretWarnings)
	}

	var warnSeen bool
	for {
		select {
		case msg := <-eng.Events():
			if im, ok := msg.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, "--allow-secrets") {
				warnSeen = true
			}
		default:
			goto drained
		}
	}
drained:
	if !warnSeen {
		t.Fatal("expected LWarn InfoMsg when bypassing secret scan with --allow-secrets")
	}

	if _, err := eng.ExecuteCommit(plan); err != nil {
		t.Fatalf("ExecuteCommit failed: %v", err)
	}
}

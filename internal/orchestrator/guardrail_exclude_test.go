package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestEffectiveGuardrailsExclude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	cfgPath := filepath.Join(home, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)

	repoExclude := t.TempDir()
	repoAllExcluded := t.TempDir()
	otherRepo := t.TempDir()

	tomlBody := `
protected_paths = [".env", " .env.* ", "secrets/**", "SECRETS/**"]
blocked_commands = ["rm -rf /", "DROP TABLE", "terraform apply", "kubectl delete"]

[repos."` + repoExclude + `"]
exclude_protected_paths = [" .ENV.* ", "does/not/exist", "secrets/**"]
exclude_blocked_commands = [" drop table ", "nonexistent cmd"]
protected_paths = ["secrets/**", "infra/prod/**"]
blocked_commands = ["helm uninstall", "KUBECTL DELETE"]

[repos."` + repoAllExcluded + `"]
exclude_protected_paths = [".env", ".env.*", "secrets/**"]
exclude_blocked_commands = ["rm -rf /", "drop table", "terraform apply", "kubectl delete"]
`
	if err := os.WriteFile(cfgPath, []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := LoadConfig()

	// 1. Partial exclude + explicit per-repo rule wins + case/trim dedup + unknown exclude ignored.
	g := cfg.EffectiveGuardrails(RepoInfo{Cwd: repoExclude, Root: repoExclude})
	wantPaths := []string{".env", "secrets/**", "infra/prod/**"}
	wantCmds := []string{"rm -rf /", "terraform apply", "kubectl delete", "helm uninstall"}
	if !reflect.DeepEqual(g.ProtectedPaths, wantPaths) {
		t.Fatalf("ProtectedPaths = %#v, want %#v", g.ProtectedPaths, wantPaths)
	}
	if !reflect.DeepEqual(g.BlockedCommands, wantCmds) {
		t.Fatalf("BlockedCommands = %#v, want %#v", g.BlockedCommands, wantCmds)
	}

	promptSec := FormatGuardrailsPrompt(g)
	if strings.Contains(promptSec, ".env.*") {
		t.Fatalf("expected excluded .env.* absent from prompt:\n%s", promptSec)
	}
	if strings.Contains(promptSec, "DROP TABLE") {
		t.Fatalf("expected excluded DROP TABLE absent from prompt:\n%s", promptSec)
	}
	if !strings.Contains(promptSec, "secrets/**") || !strings.Contains(promptSec, "infra/prod/**") || !strings.Contains(promptSec, "helm uninstall") {
		t.Fatalf("expected winning/retained rules in prompt:\n%s", promptSec)
	}

	// 2. Excluding every global rule yields empty guardrails and empty prompt.
	gEmpty := cfg.EffectiveGuardrails(RepoInfo{Cwd: repoAllExcluded, Root: repoAllExcluded})
	if !gEmpty.IsEmpty() {
		t.Fatalf("expected empty guardrails, got %+v", gEmpty)
	}
	if got := FormatGuardrailsPrompt(gEmpty); got != "" {
		t.Fatalf("expected empty guardrail prompt, got %q", got)
	}

	// 3. Unmatched repo keeps global rules (deduped case-insensitively / trimmed).
	gOther := cfg.EffectiveGuardrails(RepoInfo{Cwd: otherRepo, Root: otherRepo})
	wantOtherPaths := []string{".env", ".env.*", "secrets/**"}
	wantOtherCmds := []string{"rm -rf /", "DROP TABLE", "terraform apply", "kubectl delete"}
	if !reflect.DeepEqual(gOther.ProtectedPaths, wantOtherPaths) {
		t.Fatalf("other ProtectedPaths = %#v, want %#v", gOther.ProtectedPaths, wantOtherPaths)
	}
	if !reflect.DeepEqual(gOther.BlockedCommands, wantOtherCmds) {
		t.Fatalf("other BlockedCommands = %#v, want %#v", gOther.BlockedCommands, wantOtherCmds)
	}
}

func TestEffectiveGuardrailsExcludeGitGuardAndCommitFilter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	dir := initTestGitRepo(t)
	envPath := filepath.Join(dir, ".env")
	secretDir := filepath.Join(dir, "secrets")
	secretPath := filepath.Join(secretDir, "key.txt")

	if err := os.WriteFile(envPath, []byte("APP_ENV=original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("original-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "add", ".env", "secrets/key.txt")
	mustGit(t, dir, "commit", "-m", "add fixtures")

	// Modify both files after commit.
	if err := os.WriteFile(envPath, []byte("APP_ENV=modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("modified-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	cfg.Repos[dir] = RepoConfig{
		ExcludeProtectedPaths: []string{".env", ".env.*"},
	}

	eng := New(dir, cfg)
	g := cfg.EffectiveGuardrails(eng.Repo())

	// 1. PrepareCommit (--all) should include .env (excluded) and omit secrets/key.txt (still protected).
	plan, err := eng.PrepareCommit(context.Background(), CommitOptions{All: true, Message: "chore: update env"}, true)
	if err != nil {
		t.Fatalf("PrepareCommit failed: %v", err)
	}
	if !slices.Contains(plan.Files, ".env") {
		t.Fatalf("expected .env to be included in commit plan, got %v", plan.Files)
	}
	if slices.Contains(plan.Files, "secrets/key.txt") {
		t.Fatalf("expected secrets/key.txt to stay excluded from commit plan, got %v", plan.Files)
	}

	// 2. Post-Turn Git Guard should revert secrets/key.txt, leaving .env modified.
	reverted, violations := EnforcePostTurnGitGuard(dir, "", g)
	if !slices.Contains(reverted, "secrets/key.txt") || len(violations) != 1 {
		t.Fatalf("expected only secrets/key.txt reverted, got reverted=%v violations=%v", reverted, violations)
	}
	if slices.Contains(reverted, ".env") {
		t.Fatalf("expected .env NOT to be reverted, got %v", reverted)
	}
	gotEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotEnv) != "APP_ENV=modified\n" {
		t.Fatalf("expected .env to stay modified, got %q", string(gotEnv))
	}
	gotSecret, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSecret) != "original-secret\n" {
		t.Fatalf("expected secrets/key.txt reverted to original, got %q", string(gotSecret))
	}
}

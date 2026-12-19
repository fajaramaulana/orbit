package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fajaramaulana/orbit/internal/runner"
)

func TestLoadSkillsECCFrontmatterAndFailOpen(t *testing.T) {
	dir := t.TempDir()

	// 1. Subdirectory SKILL.md with multiline folded description, inline & multiline lists, CRLF.
	eccSkill := "---\r\n" +
		"name: go-testing\r\n" +
		"description: >\r\n" +
		"  Idiomatic Go table-driven tests\r\n" +
		"  and race detector patterns.\r\n" +
		"origin: ECC\r\n" +
		"tags: [go, testing]\r\n" +
		"triggers:\r\n" +
		"  - unit test\r\n" +
		"  - table-driven\r\n" +
		"globs:\r\n" +
		"  - \"*_test.go\"\r\n" +
		"roles: [planner, coder]\r\n" +
		"---\r\n\r\n" +
		"# Go Testing\r\nUse t.Helper() in helpers.\r\n"
	if err := os.MkdirAll(filepath.Join(dir, "go-testing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go-testing", "SKILL.md"), []byte(eccSkill), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Flat *.md skill without frontmatter.
	if err := os.WriteFile(filepath.Join(dir, "sql-safety.md"), []byte("# SQL Safety\nAlways use parameterized queries."), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Binary file (should be skipped fail-open).
	if err := os.WriteFile(filepath.Join(dir, "broken.md"), []byte("bad\x00binary"), 0o644); err != nil {
		t.Fatal(err)
	}

	skills, err := LoadSkills(dir)
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}
	if len(skills) != 2 {
		t.Fatalf("expected 2 valid skills, got %d: %+v", len(skills), skills)
	}
	if skills[0].Name != "go-testing" {
		t.Fatalf("expected sorted first skill go-testing, got %q", skills[0].Name)
	}
	if !strings.Contains(skills[0].Description, "Idiomatic Go table-driven tests") {
		t.Fatalf("unexpected description: %q", skills[0].Description)
	}
	if skills[0].Origin != "ECC" || len(skills[0].Triggers) != 2 || len(skills[0].Roles) != 2 {
		t.Fatalf("unexpected metadata parsed: %+v", skills[0])
	}
	if skills[1].Name != "sql-safety" || skills[1].Description == "" {
		t.Fatalf("unexpected flat skill: %+v", skills[1])
	}
}

func TestMatchSkillsRoleAndByteCapsAndRedaction(t *testing.T) {
	skills := []Skill{
		{
			Name:        "go-patterns",
			Description: "Go error handling patterns",
			Triggers:    []string{"go error"},
			Roles:       []string{"coder"},
			Body:        "Wrap errors with %w. Token: ghp_1234567890abcdef1234567890abcdef1234",
		},
		{
			Name:        "react-hooks",
			Description: "Frontend React hooks",
			Triggers:    []string{"react"},
			Roles:       []string{"coder"},
			Body:        "Use useMemo carefully.",
		},
		{
			Name:        "review-checklist",
			Description: "Security review checklist",
			Triggers:    []string{"go error"},
			Roles:       []string{"reviewer"},
			Body:        "Check auth boundaries.",
		},
	}

	matchedCoder := MatchSkills(skills, "fix go error wrapping", "Go", "coder", 3)
	if len(matchedCoder) != 1 || matchedCoder[0].Name != "go-patterns" {
		t.Fatalf("expected only go-patterns for coder, got %+v", matchedCoder)
	}

	matchedRev := MatchSkills(skills, "fix go error wrapping", "Go", "reviewer", 3)
	if len(matchedRev) != 1 || matchedRev[0].Name != "review-checklist" {
		t.Fatalf("expected only review-checklist for reviewer, got %+v", matchedRev)
	}

	formatted := FormatSkillsPrompt(matchedCoder, 512)
	if len(formatted) > 512 {
		t.Fatalf("expected formatted skills <= 512 bytes, got %d", len(formatted))
	}
	if strings.Contains(formatted, "ghp_1234567890") {
		t.Fatalf("expected secret redaction in formatted skills:\n%s", formatted)
	}
}

func TestSkillsConfigToggleReloadAndLoopPromptInjection(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_SKILLS", "false")

	cfgOff := LoadConfig()
	if cfgOff.Skills.IsEnabled() {
		t.Fatal("expected ORBIT_SKILLS=false to disable skills")
	}

	t.Setenv("ORBIT_SKILLS", "")
	h := newHarness(t)
	skillDir := filepath.Join(SkillsDir(), "go-testing")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: go-testing\ndescription: Go unit testing rules\ntriggers: [unit test]\nroles: [planner, coder, reviewer]\n---\nAlways run go test ./...\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	n, err := h.e.ReloadSkills()
	if err != nil || n != 1 {
		t.Fatalf("ReloadSkills() = (%d, %v), want (1, nil)", n, err)
	}

	var mu sync.Mutex
	var plannerPrompt, coderPrompt, reviewerPrompt string
	h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		switch {
		case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
			plannerPrompt = opts.Prompt
		case strings.Contains(opts.Prompt, "ROLE: CODER"):
			coderPrompt = opts.Prompt
		case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
			reviewerPrompt = opts.Prompt
		}
		mu.Unlock()
		switch {
		case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-int", Response: "STATUS: READY\n# SPEC\nok"}, nil
		case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-plan", Response: "# PLAN\n1. Add unit test"}, nil
		case strings.Contains(opts.Prompt, "ROLE: CODER"):
			_ = os.WriteFile(filepath.Join(h.repo, "ok.flag"), []byte("ok\n"), 0o644)
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-code", Response: "done"}, nil
		case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-rev", Response: "VERDICT: APPROVE\nlooks good"}, nil
		default:
			return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
		}
	}

	if err := h.e.StartTask("add unit test for parser"); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitDiscovery)
	if err := h.e.FinishDiscovery(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitApproval)
	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)

	for name, p := range map[string]string{
		"planner":  plannerPrompt,
		"coder":    coderPrompt,
		"reviewer": reviewerPrompt,
	} {
		if !strings.Contains(p, "go-testing") || !strings.Contains(p, "Always run go test ./...") {
			t.Fatalf("expected skill injected into %s prompt:\n%s", name, p)
		}
	}
}

func TestLoadSkillsSymlinkedDirectory(t *testing.T) {
	external := t.TempDir()
	extSkillDir := filepath.Join(external, "ecc-go")
	if err := os.MkdirAll(extSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extSkillDir, "SKILL.md"), []byte("---\nname: ecc-go\norigin: ECC\ndescription: Symlinked ECC pack\n---\nUse gofmt.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	skillsDir := t.TempDir()
	if err := os.Symlink(extSkillDir, filepath.Join(skillsDir, "ecc-go")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	// Broken symlink must be skipped fail-open.
	_ = os.Symlink(filepath.Join(external, "nonexistent"), filepath.Join(skillsDir, "broken-link"))

	loaded, err := LoadSkills(skillsDir)
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Name != "ecc-go" || loaded[0].Origin != "ECC" {
		t.Fatalf("expected symlinked ecc-go skill loaded, got %+v", loaded)
	}
}

func TestMatchSkillsNoShortSubstringFalsePositives(t *testing.T) {
	skills := []Skill{
		{Name: "ts-lint", Description: "TypeScript rules", Globs: []string{"*.ts"}, Body: "ts body"},
		{Name: "rust-safety", Description: "Rust ownership rules", Globs: []string{"*.rs"}, Body: "rs body"},
		{Name: "go", Description: "Golang idioms", Globs: []string{"*.go"}, Body: "go body"},
	}

	// Common words containing "ts", "rs", "go" must NOT false-match.
	if m := MatchSkills(skills, "fix good errors in tests and instincts", "Python", "coder", 3); len(m) != 0 {
		t.Fatalf("expected 0 matches for unrelated words, got %+v", m)
	}

	// Tokenized stack separators (/, +, ,) and filename extensions MUST match.
	mStack := MatchSkills(skills, "refactor parser", "Go/Python+Node,Docker", "coder", 3)
	if len(mStack) != 1 || mStack[0].Name != "go" {
		t.Fatalf("expected only go skill matched from Go/Python+Node,Docker stack, got %+v", mStack)
	}

	mFile := MatchSkills(skills, "update src/app.ts and lib.rs", "Node", "coder", 3)
	if len(mFile) != 2 {
		t.Fatalf("expected ts-lint and rust-safety matched from file extensions, got %+v", mFile)
	}
}

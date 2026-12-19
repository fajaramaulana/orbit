package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/runner"
)

func TestInstinctStoreReinforcementAndParsing(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	repo := DetectRepo(t.TempDir())
	now := time.Now().UTC()

	var items []Instinct
	var inst Instinct
	items, inst = UpsertInstinct(items, InstinctCandidate{
		Trigger:    "editing Go tests",
		Action:     "use t.TempDir() for isolation",
		Domain:     "testing",
		Scope:      "project",
		Confidence: 0.55,
		Evidence:   "iter 1",
	}, now)
	if inst.Hits != 1 || inst.Confidence != 0.55 {
		t.Fatalf("unexpected initial instinct: %+v", inst)
	}

	// Reinforcing same instinct bumps hits and confidence, clamped at 0.9.
	for i := 0; i < 5; i++ {
		items, inst = UpsertInstinct(items, InstinctCandidate{
			Trigger:  "editing Go tests",
			Action:   "use t.TempDir() for isolation",
			Scope:    "project",
			Evidence: "iter 2",
		}, now.Add(time.Minute))
	}
	if inst.Hits != 6 || inst.Confidence != 0.9 {
		t.Fatalf("expected hits=6 and clamped confidence=0.9, got %+v", inst)
	}

	path := ProjectInstinctsPath(repo)
	if err := SaveInstinctsFile(path, items); err != nil {
		t.Fatalf("SaveInstinctsFile: %v", err)
	}
	loaded, err := LoadInstinctsFile(path)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("LoadInstinctsFile = (%d, %v)", len(loaded), err)
	}

	raw := "Here are the instincts:\n```json\n[{\"trigger\":\"when running git\",\"action\":\"never force push\",\"scope\":\"global\",\"confidence\":0.8}]\n```"
	cands, err := ParseInstinctCandidates(raw)
	if err != nil || len(cands) != 1 || cands[0].Scope != "global" {
		t.Fatalf("ParseInstinctCandidates = (%+v, %v)", cands, err)
	}
}

func TestInstinctsDistillAndInjectInLoop(t *testing.T) {
	runLoop := func(t *testing.T, enabled bool) (bool, []string) {
		t.Helper()
		h := newHarness(t)
		if err := h.e.SetInstinctsEnabled(enabled); err != nil {
			t.Fatalf("SetInstinctsEnabled: %v", err)
		}
		if enabled {
			if _, err := h.e.AddManualInstinct(InstinctScopeProject, "when writing Go code", "always wrap errors with %w", 0.85); err != nil {
				t.Fatalf("AddManualInstinct: %v", err)
			}
		}

		var mu sync.Mutex
		var distillSeen bool
		var promptsSeen []string

		h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			mu.Lock()
			promptsSeen = append(promptsSeen, opts.Prompt)
			mu.Unlock()
			switch {
			case strings.Contains(opts.Prompt, "INSTINCT DISTILLATION"):
				mu.Lock()
				distillSeen = true
				mu.Unlock()
				return runner.Result{
					GotResult: true,
					Status:    "SUCCESS",
					Response:  `[{"trigger":"when adding config","action":"normalize defaults in normalize()","domain":"go","scope":"project","confidence":0.75,"evidence":"session"}]`,
				}, nil
			case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-int", Response: "STATUS: READY\n# SPEC\nok"}, nil
			case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-plan", Response: "# PLAN\n1. Write Go code"}, nil
			case strings.Contains(opts.Prompt, "ROLE: CODER"):
				_ = os.WriteFile(filepath.Join(h.repo, "ok.flag"), []byte("ok\n"), 0o644)
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-code", Response: "done"}, nil
			case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-rev", Response: "VERDICT: APPROVE\nlooks good"}, nil
			default:
				return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
			}
		}

		if err := h.e.StartTask("implement Go code config"); err != nil {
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

		if enabled {
			proj, _, err := h.e.ListInstincts()
			if err != nil || len(proj) < 2 {
				t.Fatalf("expected distilled instinct persisted, got len=%d err=%v", len(proj), err)
			}
		}
		return distillSeen, promptsSeen
	}

	distillOff, promptsOff := runLoop(t, false)
	if distillOff {
		t.Fatal("expected no distillation when instincts disabled")
	}
	for _, p := range promptsOff {
		if strings.Contains(p, "LEARNED INSTINCTS") {
			t.Fatalf("did not expect instinct injection when disabled")
		}
	}

	distillOn, promptsOn := runLoop(t, true)
	if !distillOn {
		t.Fatal("expected distillation when instincts enabled")
	}
	injected := 0
	for _, p := range promptsOn {
		if strings.Contains(p, "always wrap errors with %w") {
			injected++
		}
	}
	if injected < 3 {
		t.Fatalf("expected pre-seeded instinct injected into Planner/Coder/Reviewer prompts, got %d", injected)
	}
}

func TestInstinctsDistillTimeoutFailOpen(t *testing.T) {
	h := newHarness(t)
	if err := h.e.SetInstinctsEnabled(true); err != nil {
		t.Fatal(err)
	}
	h.e.mu.Lock()
	h.e.instinctTimeout = 25 * time.Millisecond
	h.e.mu.Unlock()

	if _, err := h.e.AddManualInstinct(InstinctScopeProject, "existing trigger", "existing action", 0.8); err != nil {
		t.Fatal(err)
	}

	h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		switch {
		case strings.Contains(opts.Prompt, "INSTINCT DISTILLATION"):
			<-ctx.Done()
			return runner.Result{}, ctx.Err()
		case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-int", Response: "STATUS: READY\n# SPEC\nok"}, nil
		case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-plan", Response: "# PLAN\n1. Work"}, nil
		case strings.Contains(opts.Prompt, "ROLE: CODER"):
			_ = os.WriteFile(filepath.Join(h.repo, "ok.flag"), []byte("ok\n"), 0o644)
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-code", Response: "done"}, nil
		case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
			return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c-rev", Response: "VERDICT: APPROVE\nlooks good"}, nil
		default:
			return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
		}
	}

	if err := h.e.StartTask("timeout fail-open test"); err != nil {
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

	snap := h.e.Snapshot()
	if snap.Status != StatusSuccess || snap.Verdict != "APPROVE" {
		t.Fatalf("expected StatusSuccess + APPROVE despite distillation timeout, got status=%s verdict=%s", snap.Status, snap.Verdict)
	}
	proj, _, err := h.e.ListInstincts()
	if err != nil || len(proj) != 1 || proj[0].Trigger != "existing trigger" {
		t.Fatalf("expected existing instinct preserved, got %+v err=%v", proj, err)
	}
}

func TestEvolveInstinctsToRulesAndSkill(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	h := newHarness(t)

	if _, err := h.e.AddManualInstinct(InstinctScopeProject, "editing orchestrator", "keep functions small", 0.85); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.AddManualInstinct(InstinctScopeGlobal, "writing git commits", "use conventional commits", 0.85); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.AddManualInstinct(InstinctScopeProject, "low conf pattern", "should not promote", 0.5); err != nil {
		t.Fatal(err)
	}

	promoted, err := h.e.EvolveToRules()
	if err != nil || promoted != 2 {
		t.Fatalf("EvolveToRules = (%d, %v), want (2, nil)", promoted, err)
	}
	// Idempotent re-run promotes 0 more.
	promotedAgain, err := h.e.EvolveToRules()
	if err != nil || promotedAgain != 0 {
		t.Fatalf("second EvolveToRules = (%d, %v), want (0, nil)", promotedAgain, err)
	}

	repoRules := LoadRepoRules(h.e.Repo())
	if !strings.Contains(repoRules, "keep functions small") || strings.Contains(repoRules, "should not promote") {
		t.Fatalf("unexpected repo rules:\n%s", repoRules)
	}
	globRules, err := os.ReadFile(GlobalEvolvedRulesPath())
	if err != nil || !strings.Contains(string(globRules), "use conventional commits") {
		t.Fatalf("unexpected global-evolved.md: err=%v body=%s", err, string(globRules))
	}

	// Add another high-confidence instinct and evolve to skill.
	if _, err := h.e.AddManualInstinct(InstinctScopeProject, "writing Go tests", "run go test -race", 0.88); err != nil {
		t.Fatal(err)
	}
	skillPath, count, err := h.e.EvolveToSkill("evolved-go")
	if err != nil || count != 1 {
		t.Fatalf("EvolveToSkill = (%q, %d, %v), want count=1", skillPath, count, err)
	}
	if _, err := os.Stat(skillPath); err != nil {
		t.Fatalf("expected skill file at %s: %v", skillPath, err)
	}
	found := false
	for _, sk := range h.e.Skills() {
		if sk.Name == "evolved-go" && strings.Contains(sk.Body, "run go test -race") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected Engine.Skills() to reload evolved-go immediately, got %+v", h.e.Skills())
	}
}

func TestEvolveInstinctsToSkillMergeAndProtectNonEvolved(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	h := newHarness(t)
	repo := h.e.Repo()

	// 1. Protect existing user-installed ECC skill from being overwritten.
	eccDir := filepath.Join(SkillsDir(), "ecc-pack")
	if err := os.MkdirAll(eccDir, 0o755); err != nil {
		t.Fatal(err)
	}
	eccPath := filepath.Join(eccDir, "SKILL.md")
	eccOriginal := "---\nname: ecc-pack\norigin: ECC\ndescription: User ECC skill\n---\nOriginal user ECC content.\n"
	if err := os.WriteFile(eccPath, []byte(eccOriginal), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.AddManualInstinct(InstinctScopeProject, "trigger one", "action one", 0.85); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.e.EvolveToSkill("ecc-pack"); err == nil {
		t.Fatal("expected error when evolving into non-orbit-evolve skill name")
	}
	gotECC, err := os.ReadFile(eccPath)
	if err != nil || string(gotECC) != eccOriginal {
		t.Fatalf("existing ECC skill was modified: %q", string(gotECC))
	}
	proj, _, err := h.e.ListInstincts()
	if err != nil || len(proj) != 1 || proj[0].PromotedTo != "" {
		t.Fatalf("expected instinct to remain unpromoted on rejection, got %+v", proj)
	}

	// 2. Repeat /evolve skill <same-name> appends deduplicated bullets and merges tags.
	// Seed domain on existing instinct before first evolve.
	proj[0].Domain = "go"
	if err := SaveInstinctsFile(ProjectInstinctsPath(repo), proj); err != nil {
		t.Fatal(err)
	}
	skillPath, count1, err := h.e.EvolveToSkill("my-evolved")
	if err != nil || count1 != 1 {
		t.Fatalf("first EvolveToSkill = (%q, %d, %v), want count=1", skillPath, count1, err)
	}

	// Add second instinct with different domain and evolve into same pack.
	proj2, err := LoadInstinctsFile(ProjectInstinctsPath(repo))
	if err != nil {
		t.Fatal(err)
	}
	proj2, _ = UpsertInstinct(proj2, InstinctCandidate{
		Trigger:    "trigger two",
		Action:     "action two",
		Domain:     "testing",
		Scope:      InstinctScopeProject,
		Confidence: 0.88,
	}, time.Now().UTC())
	if err := SaveInstinctsFile(ProjectInstinctsPath(repo), proj2); err != nil {
		t.Fatal(err)
	}

	skillPath2, count2, err := h.e.EvolveToSkill("my-evolved")
	if err != nil || count2 != 1 || skillPath2 != skillPath {
		t.Fatalf("second EvolveToSkill = (%q, %d, %v), want count=1", skillPath2, count2, err)
	}
	skills, err := LoadSkills(SkillsDir())
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}
	var merged *Skill
	for i := range skills {
		if skills[i].Name == "my-evolved" {
			merged = &skills[i]
			break
		}
	}
	if merged == nil {
		t.Fatalf("my-evolved not found in %+v", skills)
	}
	if !strings.Contains(merged.Body, "action one") || !strings.Contains(merged.Body, "action two") {
		t.Fatalf("expected both evolved instincts preserved in merged body:\n%s", merged.Body)
	}
	if strings.Join(merged.Tags, ",") != "go,testing" {
		t.Fatalf("expected merged tags [go, testing], got %v", merged.Tags)
	}

	// 3. YAML frontmatter escaping for special chars in repo.Name and Domain.
	specialRepo := repo
	specialRepo.Name = "repo: \"quoted\"\nline2"
	proj3, err := LoadInstinctsFile(ProjectInstinctsPath(specialRepo))
	if err != nil {
		t.Fatal(err)
	}
	proj3, _ = UpsertInstinct(proj3, InstinctCandidate{
		Trigger:    "yaml edge",
		Action:     "quote frontmatter",
		Domain:     "go, test]:\nbad",
		Scope:      InstinctScopeProject,
		Confidence: 0.9,
	}, time.Now().UTC())
	if err := SaveInstinctsFile(ProjectInstinctsPath(specialRepo), proj3); err != nil {
		t.Fatal(err)
	}
	yamlPath, cnt, err := EvolveInstinctsToSkill(specialRepo, "yaml-safe", 0.8)
	if err != nil || cnt != 1 {
		t.Fatalf("EvolveInstinctsToSkill(yaml-safe) = (%q, %d, %v)", yamlPath, cnt, err)
	}
	reloaded, err := LoadSkills(SkillsDir())
	if err != nil {
		t.Fatalf("LoadSkills after yaml-safe: %v", err)
	}
	var safe *Skill
	for i := range reloaded {
		if reloaded[i].Name == "yaml-safe" {
			safe = &reloaded[i]
			break
		}
	}
	if safe == nil {
		t.Fatalf("yaml-safe skill not parsed back cleanly: %+v", reloaded)
	}
	if !strings.Contains(safe.Description, `repo: "quoted" line2`) {
		t.Fatalf("unexpected round-tripped description: %q", safe.Description)
	}
	if strings.Join(safe.Tags, ",") != "go-test-bad" {
		t.Fatalf("expected sanitized tag go-test-bad, got %v", safe.Tags)
	}
}

func TestDistillSessionInstinctsPreservesConcurrentUpdates(t *testing.T) {
	h := newHarness(t)
	if err := h.e.SetInstinctsEnabled(true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.AddManualInstinct(InstinctScopeProject, "initial trigger", "initial action", 0.8); err != nil {
		t.Fatal(err)
	}

	h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		if strings.Contains(opts.Prompt, "INSTINCT DISTILLATION") {
			// Simulate concurrent /instincts add while distillation LLM turn is in flight.
			if _, err := h.e.AddManualInstinct(InstinctScopeProject, "concurrent trigger", "concurrent action", 0.75); err != nil {
				t.Errorf("concurrent AddManualInstinct failed: %v", err)
			}
			return runner.Result{
				GotResult: true,
				Status:    "SUCCESS",
				Response:  `[{"trigger":"distilled trigger","action":"distilled action","domain":"go","scope":"project","confidence":0.7,"evidence":"session"}]`,
			}, nil
		}
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
	}

	sess := &Session{
		ID:            "sess-concurrent",
		Task:          "test concurrent distillation",
		Status:        StatusSuccess,
		Verdict:       "APPROVE",
		CompletedIter: 1,
		MaxIter:       3,
	}
	h.e.distillSessionInstincts(context.Background(), sess)

	proj, _, err := h.e.ListInstincts()
	if err != nil {
		t.Fatalf("ListInstincts: %v", err)
	}
	seen := map[string]bool{}
	for _, it := range proj {
		seen[it.Trigger] = true
	}
	for _, want := range []string{"initial trigger", "concurrent trigger", "distilled trigger"} {
		if !seen[want] {
			t.Fatalf("missing %q after distillation (concurrent update clobbered): %+v", want, proj)
		}
	}
}

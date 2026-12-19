package prompts

import (
	"strings"
	"testing"
)

func TestEmbeddedPromptsExist(t *testing.T) {
	for _, r := range All {
		txt := Get(r)
		if strings.TrimSpace(txt) == "" {
			t.Fatalf("prompt for role %q is empty", r)
		}
	}
}

func TestCompose(t *testing.T) {
	out := Compose(Interviewer, "", "  # CONTEXT\nfoo  ", "")
	if !strings.Contains(out, "INTERVIEWER") || !strings.Contains(out, "# CONTEXT\nfoo") {
		t.Fatalf("unexpected composed prompt:\n%s", out)
	}
}

func TestQuickAndCoderGitPolicy(t *testing.T) {
	quick := Get(Quick)
	if strings.Contains(quick, "any other git write operation") {
		t.Fatalf("Quick prompt should no longer ban all git write operations:\n%s", quick)
	}
	for _, want := range []string{"git commit", "git push", "git branch -d", "git push --delete", "gh repo delete"} {
		if !strings.Contains(quick, want) {
			t.Fatalf("Quick prompt missing %q:\n%s", want, quick)
		}
	}

	coder := Get(Coder)
	if !strings.Contains(coder, "**NEVER** run `git commit`, `git push`") {
		t.Fatalf("Coder prompt should still forbid git commit/push:\n%s", coder)
	}
}

func TestBuildCodeReviewAndCommitPrompts(t *testing.T) {
	rev := BuildCodeReviewPrompt("staged", "diff --git a/a.go b/a.go\n+var x = 1", "# REPO\ngo", "# GUARDRAILS")
	for _, want := range []string{"READ-ONLY", "[CRITICAL]", "[WARN]", "[NIT]", "No issues found.", "Target: staged", "diff --git a/a.go b/a.go"} {
		if !strings.Contains(rev, want) {
			t.Fatalf("review prompt missing %q:\n%s", want, rev)
		}
	}

	cm := BuildCommitMessagePrompt([]string{"a.go", "b.go"}, "diff --git a/a.go b/a.go\n+func Foo() {}", "# REPO\ngo")
	for _, want := range []string{"READ-ONLY", "Conventional Commits", "72 characters", "- a.go", "- b.go", "diff --git a/a.go b/a.go"} {
		if !strings.Contains(cm, want) {
			t.Fatalf("commit prompt missing %q:\n%s", want, cm)
		}
	}
}

func TestBuildPromptsDynamicBacktickFence(t *testing.T) {
	diff3 := "diff --git a/README.md b/README.md\n+```go\n+func main() {}\n+```"
	rev3 := BuildCodeReviewPrompt("", diff3, "", "")
	if !strings.Contains(rev3, "````diff\n"+diff3+"\n````\n") {
		t.Fatalf("expected 4-backtick fence for diff containing ```:\n%s", rev3)
	}
	cm3 := BuildCommitMessagePrompt(nil, diff3, "")
	if !strings.Contains(cm3, "````diff\n"+diff3+"\n````\n") {
		t.Fatalf("expected 4-backtick fence in commit prompt:\n%s", cm3)
	}

	diff4 := "diff --git a/README.md b/README.md\n+````md\n+hello\n+````"
	rev4 := BuildCodeReviewPrompt("", diff4, "", "")
	if !strings.Contains(rev4, "`````diff\n"+diff4+"\n`````\n") {
		t.Fatalf("expected 5-backtick fence for diff containing ````:\n%s", rev4)
	}
	cm4 := BuildCommitMessagePrompt(nil, diff4, "")
	if !strings.Contains(cm4, "`````diff\n"+diff4+"\n`````\n") {
		t.Fatalf("expected 5-backtick fence in commit prompt:\n%s", cm4)
	}

	if !strings.Contains(Get(Reviewer), "VERDICT: APPROVE") || !strings.Contains(Get(Reviewer), "NEVER include `[BLOCKER]` or `[MAJOR]`") {
		t.Fatal("reviewer.md missing rule forbidding [BLOCKER]/[MAJOR] tags on APPROVE")
	}
}

func TestBuildPRDescriptionAndReviewFixPrompts(t *testing.T) {
	diffWithTicks := "diff --git a/README.md b/README.md\n+```go\n+func hello() {}\n+```"
	prDesc := BuildPRDescriptionPrompt(
		"add PR workflow",
		"spec body",
		"plan body",
		"feat(orchestrator): add PR workflow",
		"feature/add-pr-workflow",
		"development",
		"- `go test ./...`: PASS",
		" 1 file changed",
		diffWithTicks,
	)
	for _, want := range []string{
		"READ-ONLY",
		"TITLE:",
		"## Ringkasan Perubahan",
		"## Detail Teknis",
		"## Catatan Deploy / Environment",
		"## Verifikasi",
		"feature/add-pr-workflow -> development",
		"- `go test ./...`: PASS",
		"````diff\n" + diffWithTicks + "\n````\n",
	} {
		if !strings.Contains(prDesc, want) {
			t.Fatalf("BuildPRDescriptionPrompt missing %q:\n%s", want, prDesc)
		}
	}

	fixPrompt := BuildPRReviewFixPrompt(
		"https://github.com/org/repo/pull/12",
		"feature/add-pr-workflow",
		"- [CRITICAL] a.go:10 — nil pointer",
		"FAIL TestFoo",
	)
	for _, want := range []string{
		"NEVER",
		"git commit",
		"git push",
		"gh pr merge",
		"glab mr merge",
		"https://github.com/org/repo/pull/12",
		"feature/add-pr-workflow",
		"[CRITICAL] a.go:10",
		"FAIL TestFoo",
	} {
		if !strings.Contains(fixPrompt, want) {
			t.Fatalf("BuildPRReviewFixPrompt missing %q:\n%s", want, fixPrompt)
		}
	}
}

func TestBuildMemorySummarizePrompt(t *testing.T) {
	out := BuildMemorySummarizePrompt("orbit", "## Existing\n- Uses Go\n```sh\nmake test\n```", "## Task\nAdd memory", 2048)
	for _, want := range []string{
		"READ-ONLY",
		"NEVER create, edit, or delete any file",
		"NEVER store secrets",
		"<= 2048 bytes",
		"without an outer code fence",
		"# REPOSITORY\norbit",
		"# EXISTING MEMORY SUMMARY\n````markdown\n",
		"# NEW SESSION ROLLOUT\n```markdown\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("memory summarize prompt missing %q:\n%s", want, out)
		}
	}

	noPrev := BuildMemorySummarizePrompt("", "", "rollout", 0)
	if strings.Contains(noPrev, "# EXISTING MEMORY SUMMARY") {
		t.Fatalf("expected no existing summary section when empty:\n%s", noPrev)
	}
	if !strings.Contains(noPrev, "<= 4096 bytes") {
		t.Fatalf("expected default 4096 byte cap hint:\n%s", noPrev)
	}
}

func TestBuildInstinctDistillPrompt(t *testing.T) {
	rollout := "## Session\n```go\nfunc TestFoo(t *testing.T) {}\n```"
	out := BuildInstinctDistillPrompt("orbit", "Go", `[{"trigger":"t","action":"a"}]`, rollout)
	for _, want := range []string{
		"READ-ONLY",
		"NEVER create, edit, or delete any file",
		"raw JSON array",
		"NEVER store secrets",
		"# REPOSITORY\norbit",
		"# DETECTED STACK\nGo",
		"# EXISTING INSTINCTS\n```json\n",
		"# SESSION ROLLOUT\n````markdown\n" + rollout + "\n````\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("BuildInstinctDistillPrompt missing %q:\n%s", want, out)
		}
	}
}

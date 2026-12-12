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

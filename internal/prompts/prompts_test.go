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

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

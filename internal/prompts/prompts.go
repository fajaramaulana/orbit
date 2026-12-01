// Package prompts embeds every role system prompt into the orbit binary so
// nothing is ever written into the target repository.
package prompts

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed *.md
var files embed.FS

// Role identifies an agent persona used by the orchestrator.
type Role string

const (
	Interviewer     Role = "interviewer"
	GoalInterviewer Role = "goal_interviewer"
	Planner         Role = "planner"
	Coder           Role = "coder"
	Reviewer        Role = "reviewer"
	Quick           Role = "quick"
	SpecRequest     Role = "spec_request"
)

// All lists every embedded prompt.
var All = []Role{Interviewer, GoalInterviewer, Planner, Coder, Reviewer, Quick, SpecRequest}

// Get returns the embedded markdown for a role.
func Get(r Role) string {
	b, err := files.ReadFile(string(r) + ".md")
	if err != nil {
		panic(fmt.Sprintf("prompts: missing embedded prompt %q: %v", r, err))
	}
	return strings.TrimSpace(string(b))
}

// Compose joins the role system prompt with additional context sections.
// Empty sections are skipped.
func Compose(r Role, sections ...string) string {
	var b strings.Builder
	b.WriteString(Get(r))
	for _, s := range sections {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		b.WriteString("\n\n---\n\n")
		b.WriteString(s)
	}
	return b.String()
}

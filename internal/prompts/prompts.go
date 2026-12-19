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

// BuildCodeReviewPrompt builds a read-only code review prompt that emits
// structured per-file severity findings ([CRITICAL], [WARN], [NIT]).
func BuildCodeReviewPrompt(targetLabel, diffText, repoContext, guardrails string) string {
	var b strings.Builder
	b.WriteString("# CODE REVIEW (READ-ONLY)\n")
	b.WriteString("You are performing a strict, read-only pre-commit code review.\n")
	b.WriteString("NEVER create, edit, or delete any file, and NEVER run git write operations.\n\n")
	if targetLabel != "" {
		b.WriteString("Target: ")
		b.WriteString(strings.TrimSpace(targetLabel))
		b.WriteString("\n\n")
	}
	b.WriteString("Output format:\n")
	b.WriteString("- List each concrete finding on its own bullet line using the exact format:\n")
	b.WriteString("  - [CRITICAL] path/to/file:line — concise issue and fix\n")
	b.WriteString("  - [WARN] path/to/file:line — concise issue and fix\n")
	b.WriteString("  - [NIT] path/to/file:line — concise suggestion\n")
	b.WriteString("- If there are no issues, output: `No issues found.`\n")
	b.WriteString("- End with a brief 1-2 sentence summary.\n")

	if rc := strings.TrimSpace(repoContext); rc != "" {
		b.WriteString("\n---\n\n")
		b.WriteString(rc)
	}
	if gr := strings.TrimSpace(guardrails); gr != "" {
		b.WriteString("\n---\n\n")
		b.WriteString(gr)
	}
	diff := strings.TrimSpace(diffText)
	fence := markdownFence(diff)
	b.WriteString("\n---\n\n# DIFF TO REVIEW\n" + fence + "diff\n")
	b.WriteString(diff)
	b.WriteString("\n" + fence + "\n")
	return b.String()
}

// BuildCommitMessagePrompt builds a read-only prompt that outputs a raw
// Conventional Commit message with no markdown fences or commentary.
func BuildCommitMessagePrompt(files []string, diffText, repoContext string) string {
	var b strings.Builder
	b.WriteString("# GENERATE CONVENTIONAL COMMIT MESSAGE (READ-ONLY)\n")
	b.WriteString("You are generating a git commit message for the selected changes below.\n")
	b.WriteString("NEVER create, edit, or delete any file, and NEVER run any git commands.\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Follow Conventional Commits: `type(scope): subject` (or `type: subject`).\n")
	b.WriteString("- Keep the subject line <= 72 characters, imperative mood, lowercase type.\n")
	b.WriteString("- Optionally include a blank line and a concise bulleted body if multiple distinct changes are present.\n")
	b.WriteString("- Output ONLY the raw commit message text. Do NOT wrap in markdown code fences or add commentary.\n\n")
	if len(files) > 0 {
		b.WriteString("# SELECTED FILES\n")
		for _, f := range files {
			b.WriteString("- ")
			b.WriteString(f)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	if rc := strings.TrimSpace(repoContext); rc != "" {
		b.WriteString(rc)
		b.WriteString("\n\n")
	}
	diff := strings.TrimSpace(diffText)
	fence := markdownFence(diff)
	b.WriteString("# DIFF\n" + fence + "diff\n")
	b.WriteString(diff)
	b.WriteString("\n" + fence + "\n")
	return b.String()
}

// BuildPRDescriptionPrompt builds a read-only prompt that generates a conventional
// PR/MR title and a detailed 4-section description in Indonesian.
func BuildPRDescriptionPrompt(task, spec, plan, commitMsg, branch, baseBranch, verifySummary, diffStat, diffText string) string {
	var b strings.Builder
	b.WriteString("# GENERATE PR / MR TITLE & DESCRIPTION (READ-ONLY)\n")
	b.WriteString("You are generating a Pull Request / Merge Request title and detailed description.\n")
	b.WriteString("NEVER create, edit, or delete any file, and NEVER run any git, gh, or glab commands.\n\n")
	b.WriteString("Output format (STRICT):\n")
	b.WriteString("- First line MUST be: `TITLE: <type>(<scope>): <specific subject>` (e.g. `feat(orchestrator): ...`, `fix(cli): ...`, `chore(deps): ...`).\n")
	b.WriteString("- Follow with a blank line, then the exact 4 markdown sections below:\n")
	b.WriteString("  1. `## Ringkasan Perubahan` — what changed and why.\n")
	b.WriteString("  2. `## Detail Teknis` — per-file / component breakdown.\n")
	b.WriteString("  3. `## Catatan Deploy / Environment` — new env vars, config, or ops steps (write `Tidak ada.` if none).\n")
	b.WriteString("  4. `## Verifikasi` — commands/tests run with exact results, plus any untested scope.\n\n")

	if t := strings.TrimSpace(task); t != "" {
		b.WriteString("# TASK\n" + t + "\n\n")
	}
	if branch != "" || baseBranch != "" {
		fmt.Fprintf(&b, "# BRANCH\n%s -> %s\n\n", strings.TrimSpace(branch), strings.TrimSpace(baseBranch))
	}
	if cm := strings.TrimSpace(commitMsg); cm != "" {
		b.WriteString("# COMMIT MESSAGE\n" + cm + "\n\n")
	}
	if vs := strings.TrimSpace(verifySummary); vs != "" {
		b.WriteString("# VERIFICATION RESULTS\n" + vs + "\n\n")
	}
	if ds := strings.TrimSpace(diffStat); ds != "" {
		b.WriteString("# DIFF STAT\n" + ds + "\n\n")
	}
	if sp := strings.TrimSpace(spec); sp != "" {
		b.WriteString("# SPEC\n" + sp + "\n\n")
	}
	if pl := strings.TrimSpace(plan); pl != "" {
		b.WriteString("# PLAN\n" + pl + "\n\n")
	}
	if diff := strings.TrimSpace(diffText); diff != "" {
		fence := markdownFence(diff)
		b.WriteString("# DIFF\n" + fence + "diff\n")
		b.WriteString(diff)
		b.WriteString("\n" + fence + "\n")
	}
	return b.String()
}

// BuildPRReviewFixPrompt builds a coder prompt to fix PR/MR review findings or CI failures.
func BuildPRReviewFixPrompt(prURL, branch, reviewFindings, ciOutput string) string {
	var b strings.Builder
	b.WriteString("# PR / MR REVIEW & CI FIX\n")
	b.WriteString("Fix every issue listed below in the working tree.\n")
	b.WriteString("Rules:\n")
	b.WriteString("- **NEVER** run `git commit`, `git push`, `gh pr merge`, `glab mr merge`, `git branch -d`, `git branch -D`, `git push --delete`, or force-push.\n")
	b.WriteString("- Keep changes minimal, idiomatic, and covered by tests where applicable.\n\n")
	if prURL != "" {
		b.WriteString("- **PR/MR:** " + strings.TrimSpace(prURL) + "\n")
	}
	if branch != "" {
		b.WriteString("- **Branch:** " + strings.TrimSpace(branch) + "\n")
	}
	b.WriteByte('\n')
	if rf := strings.TrimSpace(reviewFindings); rf != "" {
		b.WriteString("## Review Findings\n" + rf + "\n\n")
	}
	if ci := strings.TrimSpace(ciOutput); ci != "" {
		fence := markdownFence(ci)
		b.WriteString("## CI Status / Output\n" + fence + "\n" + ci + "\n" + fence + "\n")
	}
	return b.String()
}

// BuildMemorySummarizePrompt builds a read-only prompt that consolidates a
// finished session rollout into a concise per-repository memory_summary.md.
func BuildMemorySummarizePrompt(repoName, existingSummary, rolloutDigest string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	var b strings.Builder
	b.WriteString("# LOCAL SESSION MEMORY CONSOLIDATION (READ-ONLY)\n")
	b.WriteString("You are updating a persistent per-repository `memory_summary.md` from a finished session rollout.\n")
	b.WriteString("NEVER create, edit, or delete any file, and NEVER run shell or git commands.\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Consolidate durable repository knowledge: architecture, build/test commands, conventions, recurring pitfalls, and recent decisions.\n")
	b.WriteString("- Merge the new rollout into the existing summary, pruning stale or superseded details.\n")
	b.WriteString("- NEVER store secrets, tokens, API keys, passwords, or raw credentials.\n")
	b.WriteString(fmt.Sprintf("- Keep the entire output concise and strictly <= %d bytes.\n", maxBytes))
	b.WriteString("- Output ONLY raw markdown for `memory_summary.md` without an outer code fence or preamble.\n\n")

	if rn := strings.TrimSpace(repoName); rn != "" {
		b.WriteString("# REPOSITORY\n")
		b.WriteString(rn)
		b.WriteString("\n\n")
	}
	if prev := strings.TrimSpace(existingSummary); prev != "" {
		prevFence := markdownFence(prev)
		b.WriteString("# EXISTING MEMORY SUMMARY\n")
		b.WriteString(prevFence + "markdown\n")
		b.WriteString(prev)
		b.WriteString("\n" + prevFence + "\n\n")
	}
	digest := strings.TrimSpace(rolloutDigest)
	rolloutFence := markdownFence(digest)
	b.WriteString("# NEW SESSION ROLLOUT\n")
	b.WriteString(rolloutFence + "markdown\n")
	b.WriteString(digest)
	b.WriteString("\n" + rolloutFence + "\n")
	return b.String()
}

// BuildInstinctDistillPrompt builds a read-only prompt that distills atomic
// confidence-scored instincts from a finished session rollout as a JSON array.
func BuildInstinctDistillPrompt(repoName, stackLabel, existingJSON, rolloutDigest string) string {
	var b strings.Builder
	b.WriteString("# CONTINUOUS LEARNING — INSTINCT DISTILLATION (READ-ONLY)\n")
	b.WriteString("You are extracting durable, atomic engineering instincts from a finished session rollout.\n")
	b.WriteString("NEVER create, edit, or delete any file, and NEVER run shell or git commands.\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Output ONLY a raw JSON array (no markdown fences or commentary). Return `[]` if nothing durable was learned.\n")
	b.WriteString("- Each element must be an object with:\n")
	b.WriteString("  - `trigger` (string): concise condition/context when this applies\n")
	b.WriteString("  - `action` (string): concrete, actionable behavior or fix\n")
	b.WriteString("  - `domain` (string): short category (e.g. `go`, `testing`, `git`, `ui`, `general`)\n")
	b.WriteString("  - `scope` (string): `project` (repo-specific) or `global` (cross-repo)\n")
	b.WriteString("  - `confidence` (number): 0.3 to 0.9 (use ~0.55 for first observation, higher when strongly evidenced)\n")
	b.WriteString("  - `evidence` (string): brief 1-line justification from the rollout\n")
	b.WriteString("- Reinforce existing instincts if the rollout confirms them; avoid trivial or one-off noise.\n")
	b.WriteString("- NEVER store secrets, tokens, API keys, passwords, or raw credentials.\n\n")

	if rn := strings.TrimSpace(repoName); rn != "" {
		b.WriteString("# REPOSITORY\n")
		b.WriteString(rn)
		b.WriteString("\n\n")
	}
	if st := strings.TrimSpace(stackLabel); st != "" {
		b.WriteString("# DETECTED STACK\n")
		b.WriteString(st)
		b.WriteString("\n\n")
	}
	if ex := strings.TrimSpace(existingJSON); ex != "" {
		exFence := markdownFence(ex)
		b.WriteString("# EXISTING INSTINCTS\n")
		b.WriteString(exFence + "json\n")
		b.WriteString(ex)
		b.WriteString("\n" + exFence + "\n\n")
	}
	digest := strings.TrimSpace(rolloutDigest)
	rolloutFence := markdownFence(digest)
	b.WriteString("# SESSION ROLLOUT\n")
	b.WriteString(rolloutFence + "markdown\n")
	b.WriteString(digest)
	b.WriteString("\n" + rolloutFence + "\n")
	return b.String()
}

func markdownFence(content string) string {
	maxRun := 2
	run := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", maxRun+1)
}

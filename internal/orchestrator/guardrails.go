package orchestrator

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// Guardrails holds safety rules (protected file paths and blocked shell
// commands) enforced across planner prompts, PLAN.md inspection, coder prompts,
// and the post-turn git guard.
type Guardrails struct {
	ProtectedPaths  []string `json:"protected_paths,omitempty"`
	BlockedCommands []string `json:"blocked_commands,omitempty"`
}

// IsEmpty reports whether no guardrail rules are configured.
func (g Guardrails) IsEmpty() bool {
	return len(g.ProtectedPaths) == 0 && len(g.BlockedCommands) == 0
}

// FormatGuardrailsPrompt renders the safety guardrail section injected into
// planner, coder, and reviewer prompts.
func FormatGuardrailsPrompt(g Guardrails) string {
	if g.IsEmpty() {
		return ""
	}
	var b strings.Builder
	b.WriteString("# SAFETY GUARDRAILS (STRICTLY ENFORCED BY ORBIT)\n")
	if len(g.ProtectedPaths) > 0 {
		b.WriteString("## Protected Paths (NEVER create, edit, or delete)\n")
		for _, p := range g.ProtectedPaths {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
		b.WriteString("Any modification to a protected path will be automatically reverted by orbit's Post-Turn Git Guard and will fail iteration verification.\n")
	}
	if len(g.BlockedCommands) > 0 {
		if len(g.ProtectedPaths) > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("## Blocked Commands (NEVER execute or include in PLAN.md)\n")
		for _, c := range g.BlockedCommands {
			fmt.Fprintf(&b, "- `%s`\n", c)
		}
	}
	return strings.TrimSpace(b.String())
}

// MatchProtectedPath reports whether relPath matches any protected_paths glob
// pattern (supporting `*`, `?`, and `**` across directories). Patterns without
// `/` also match against the file's basename so `.env*` protects nested `.env`.
func MatchProtectedPath(relPath string, patterns []string) (bool, string) {
	norm := normalizeRelPath(relPath)
	if norm == "" {
		return false, ""
	}
	base := filepath.Base(norm)
	for _, raw := range patterns {
		pat := normalizeRelPath(raw)
		if pat == "" {
			continue
		}
		if globMatch(pat, norm) {
			return true, raw
		}
		if !strings.Contains(pat, "/") && globMatch(pat, base) {
			return true, raw
		}
	}
	return false, ""
}

func normalizeRelPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(p)
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	return p
}

// globMatch matches a slash-separated path against a glob pattern supporting
// `*`, `?`, and `**` (matching zero or more path segments).
func globMatch(pattern, target string) bool {
	if pattern == target {
		return true
	}
	pSegs := strings.Split(pattern, "/")
	tSegs := strings.Split(target, "/")
	return matchSegments(pSegs, tSegs)
}

func matchSegments(pSegs, tSegs []string) bool {
	for len(pSegs) > 0 {
		if pSegs[0] == "**" {
			// Collapse consecutive **
			for len(pSegs) > 1 && pSegs[1] == "**" {
				pSegs = pSegs[1:]
			}
			if len(pSegs) == 1 {
				return true
			}
			for i := 0; i <= len(tSegs); i++ {
				if matchSegments(pSegs[1:], tSegs[i:]) {
					return true
				}
			}
			return false
		}
		if len(tSegs) == 0 {
			return false
		}
		ok, err := filepath.Match(pSegs[0], tSegs[0])
		if err != nil || !ok {
			return false
		}
		pSegs = pSegs[1:]
		tSegs = tSegs[1:]
	}
	return len(tSegs) == 0
}

var (
	backtickTokenRe = regexp.MustCompile("`([^`\n]+)`")
	negationHintRe  = regexp.MustCompile(`(?i)\b(do not|don't|never|avoid|forbidden|blocked|prohibited|must not)\b`)
)

// CheckPlanGuardrails inspects a generated PLAN.md for references to
// protected_paths or blocked_commands, returning human-readable violation items.
func CheckPlanGuardrails(planMD string, g Guardrails) []string {
	if g.IsEmpty() || strings.TrimSpace(planMD) == "" {
		return nil
	}
	var violations []string
	seen := map[string]bool{}
	add := func(v string) {
		if !seen[v] {
			seen[v] = true
			violations = append(violations, v)
		}
	}

	lines := strings.Split(strings.ReplaceAll(planMD, "\r\n", "\n"), "\n")
	inFileChanges := false
	for _, ln := range lines {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "## ") {
			inFileChanges = strings.Contains(strings.ToLower(trim), "file changes")
			continue
		}
		if trim == "" || negationHintRe.MatchString(trim) {
			continue
		}

		// 1. Check blocked commands (case-insensitive substring match).
		low := strings.ToLower(trim)
		for _, bc := range g.BlockedCommands {
			bcTrim := strings.TrimSpace(bc)
			if bcTrim == "" {
				continue
			}
			if strings.Contains(low, strings.ToLower(bcTrim)) {
				add(fmt.Sprintf("blocked command %q referenced in PLAN.md", bcTrim))
			}
		}

		// 2. Check protected paths in markdown tables (especially ## File Changes)
		// and backtick tokens.
		var candidates []string
		for _, m := range backtickTokenRe.FindAllStringSubmatch(trim, -1) {
			tok := strings.TrimSpace(m[1])
			if tok != "" && !strings.ContainsAny(tok, " \t") {
				candidates = append(candidates, tok)
			}
		}
		if inFileChanges && strings.HasPrefix(trim, "|") {
			cols := strings.Split(trim, "|")
			if len(cols) >= 2 {
				cell := strings.Trim(strings.TrimSpace(cols[1]), "`* ")
				if cell != "" && !strings.HasPrefix(cell, "-") && !strings.EqualFold(cell, "file") {
					candidates = append(candidates, cell)
				}
			}
		}
		for _, cand := range candidates {
			if ok, pat := MatchProtectedPath(cand, g.ProtectedPaths); ok {
				add(fmt.Sprintf("protected path %q (matches %q) referenced in PLAN.md", cand, pat))
			}
		}
	}
	return violations
}

// EnforcePostTurnGitGuard checks changed/untracked files in repoRoot against
// g.ProtectedPaths. Any violating file is auto-reverted to snapshotHash (or
// HEAD if snapshotHash is empty) and reported in violations.
func EnforcePostTurnGitGuard(repoRoot, snapshotHash string, g Guardrails) (reverted []string, violations []string) {
	if len(g.ProtectedPaths) == 0 || repoRoot == "" {
		return nil, nil
	}
	changed := GitChangedFiles(repoRoot)
	for _, cf := range changed {
		ok, pat := MatchProtectedPath(cf.Path, g.ProtectedPaths)
		if !ok {
			continue
		}
		if err := RevertFile(repoRoot, cf.Path, snapshotHash); err != nil {
			violations = append(violations, fmt.Sprintf("%s (matched %q; revert failed: %v)", cf.Path, pat, err))
			continue
		}
		reverted = append(reverted, cf.Path)
		violations = append(violations, fmt.Sprintf("%s (matched %q — auto-reverted)", cf.Path, pat))
	}
	return reverted, violations
}

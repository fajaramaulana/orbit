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
	var paths []string
	if strings.TrimSpace(snapshotHash) != "" {
		paths = GitChangedFilesSinceSnapshot(repoRoot, snapshotHash)
	} else {
		for _, cf := range GitChangedFiles(repoRoot) {
			paths = append(paths, cf.Path)
		}
	}
	for _, p := range paths {
		ok, pat := MatchProtectedPath(p, g.ProtectedPaths)
		if !ok {
			continue
		}
		if err := RevertFile(repoRoot, p, snapshotHash); err != nil {
			violations = append(violations, fmt.Sprintf("%s (matched %q; revert failed: %v)", p, pat, err))
			continue
		}
		reverted = append(reverted, p)
		violations = append(violations, fmt.Sprintf("%s (matched %q — auto-reverted)", p, pat))
	}
	return reverted, violations
}

type secretPattern struct {
	kind string
	re   *regexp.Regexp
}

var (
	// Ordered from most specific (multi-line PEM, provider prefixes) to generic.
	secretPatterns = []secretPattern{
		{
			kind: "private_key",
			re:   regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
		},
		{
			kind: "anthropic_key",
			re:   regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`),
		},
		{
			kind: "openai_key",
			re:   regexp.MustCompile(`\bsk-(?:proj-|svcacct-|live-|test-)?[A-Za-z0-9_-]{20,}\b`),
		},
		{
			kind: "aws_key",
			re:   regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		},
		{
			kind: "google_api_key",
			re:   regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		},
		{
			kind: "github_token",
			re:   regexp.MustCompile(`\b(?:github_pat_[A-Za-z0-9_]{20,}|gh[pousr]_[A-Za-z0-9]{20,})\b`),
		},
		{
			kind: "slack_token",
			re:   regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}\b`),
		},
	}

	bearerSecretRe = regexp.MustCompile(`(?i)\b(Bearer[ \t]+)([A-Za-z0-9._~+/=-]{16,})`)
	assignSecretRe = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:SECRET(?:_ACCESS)?_KEY|SECRET|TOKEN|PASSWORD|API_KEY))\b(["']?[ \t]*(?::=|=|:)[ \t]*)(?:"([^"\s]{8,})"|'([^'\s]{8,})'|([^\s"'` + "`" + `,;{}()\[\]]{8,}))`)

	goSelectorRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	camelIdentRe  = regexp.MustCompile(`^[a-z]+[A-Z][A-Za-z]*$`)
	pascalIdentRe = regexp.MustCompile(`^[A-Z][a-z]+[A-Z][A-Za-z]*$`)
)

// RedactSecrets masks high-confidence credentials in s with [REDACTED:<type>]
// while preserving surrounding code, file paths, and non-secret identifiers.
// It returns the redacted string and the number of replacements performed.
func RedactSecrets(s string) (redacted string, count int) {
	if s == "" {
		return s, 0
	}
	out := s

	// 1. Fixed-format provider keys & PEM blocks.
	for _, sp := range secretPatterns {
		tag := "[REDACTED:" + sp.kind + "]"
		matches := sp.re.FindAllStringIndex(out, -1)
		if len(matches) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(out))
		last := 0
		for _, m := range matches {
			b.WriteString(out[last:m[0]])
			b.WriteString(tag)
			last = m[1]
			count++
		}
		b.WriteString(out[last:])
		out = b.String()
	}

	// 2. Bearer <token> (preserve "Bearer " prefix).
	if matches := bearerSecretRe.FindAllStringSubmatchIndex(out, -1); len(matches) > 0 {
		var b strings.Builder
		b.Grow(len(out))
		last := 0
		for _, m := range matches {
			val := out[m[4]:m[5]]
			if strings.Contains(val, "[REDACTED:") {
				continue
			}
			b.WriteString(out[last:m[4]])
			b.WriteString("[REDACTED:bearer_token]")
			last = m[5]
			count++
		}
		b.WriteString(out[last:])
		out = b.String()
	}

	// 3. Generic credential assignments (SECRET / TOKEN / PASSWORD / API_KEY).
	if matches := assignSecretRe.FindAllStringSubmatchIndex(out, -1); len(matches) > 0 {
		var b strings.Builder
		b.Grow(len(out))
		last := 0
		for _, m := range matches {
			var valStart, valEnd int
			var quoted bool
			switch {
			case m[6] >= 0:
				valStart, valEnd, quoted = m[6], m[7], true
			case m[8] >= 0:
				valStart, valEnd, quoted = m[8], m[9], true
			default:
				valStart, valEnd, quoted = m[10], m[11], false
			}
			var nextByte byte
			if m[1] < len(out) {
				nextByte = out[m[1]]
			}
			if !isLikelySecretValue(out[valStart:valEnd], quoted, nextByte) {
				continue
			}
			b.WriteString(out[last:valStart])
			b.WriteString("[REDACTED:secret]")
			last = valEnd
			count++
		}
		b.WriteString(out[last:])
		out = b.String()
	}

	return out, count
}

func isLikelySecretValue(val string, quoted bool, nextByte byte) bool {
	if strings.Contains(val, "[REDACTED:") {
		return false
	}
	if strings.HasPrefix(val, "$") {
		return false
	}
	if (strings.HasPrefix(val, "<") && strings.HasSuffix(val, ">")) ||
		(strings.HasPrefix(val, "{{") && strings.HasSuffix(val, "}}")) {
		return false
	}
	if strings.Contains(val, "%s") || strings.Contains(val, "%q") || strings.Contains(val, "%v") {
		return false
	}
	low := strings.ToLower(val)
	for _, dummy := range []string{"changeme", "placeholder", "example", "redacted", "your_token_here", "your-api-key"} {
		if strings.Contains(low, dummy) {
			return false
		}
	}
	if !quoted {
		if nextByte == '(' || nextByte == '[' || nextByte == '.' {
			return false
		}
		if goSelectorRe.MatchString(val) {
			segs := strings.Split(val, ".")
			shortNonJWT := true
			for _, seg := range segs {
				if len(seg) > 32 || strings.HasPrefix(seg, "eyJ") {
					shortNonJWT = false
					break
				}
			}
			if shortNonJWT {
				return false
			}
		}
		if camelIdentRe.MatchString(val) || pascalIdentRe.MatchString(val) {
			return false
		}
	}
	return true
}

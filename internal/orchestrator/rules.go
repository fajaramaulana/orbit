package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/fajaramaulana/orbit/internal/runner"
)

var (
	mentionDiffRe   = regexp.MustCompile(`(^|\s)@diff(\b|$)`)
	mentionStagedRe = regexp.MustCompile(`(^|\s)@staged(\b|$)`)
	mentionVerifyRe = regexp.MustCompile(`(^|\s)@verify(\b|$)`)
)

// RepoRulesPath returns ~/.config/orbit/rules/<repo-hash>.md (zero repo clutter).
func RepoRulesPath(r RepoInfo) string {
	return filepath.Join(RulesDir(), r.Hash+".md")
}

// GlobalEvolvedRulesPath returns ~/.config/orbit/rules/global-evolved.md,
// auto-discovered by discoverGlobalRules() via global-*.md.
func GlobalEvolvedRulesPath() string {
	return filepath.Join(RulesDir(), "global-evolved.md")
}

// LoadRepoRules reads persistent per-repo correction rules stored via /remember.
func LoadRepoRules(r RepoInfo) string {
	b, err := os.ReadFile(RepoRulesPath(r))
	if err != nil {
		return ""
	}
	txt := strings.TrimSpace(string(b))
	if txt == "" {
		return ""
	}
	return "# PER-REPO CORRECTION RULES (/remember)\n" + runner.TruncateMiddle(txt, 12*1024)
}

// AddRepoRule appends a persistent correction rule for the repository.
func AddRepoRule(r RepoInfo, rule string) error {
	_, err := AddRepoRuleDedup(r, rule)
	return err
}

// AddRepoRuleDedup appends a persistent correction rule for the repository,
// returning added=false when an identical rule line already exists.
func AddRepoRuleDedup(r RepoInfo, rule string) (bool, error) {
	header := fmt.Sprintf("# Rules for %s (%s)\n\n", r.Name, r.Cwd)
	return appendRuleToFile(RepoRulesPath(r), header, rule)
}

// AddGlobalRule appends a persistent global rule to global-evolved.md,
// skipping exact duplicate lines.
func AddGlobalRule(rule string) error {
	_, err := AddGlobalRuleDedup(rule)
	return err
}

// AddGlobalRuleDedup appends a persistent global rule to global-evolved.md,
// returning added=false when an identical rule line already exists.
func AddGlobalRuleDedup(rule string) (bool, error) {
	return appendRuleToFile(GlobalEvolvedRulesPath(), "# Global Evolved Rules (/evolve)\n\n", rule)
}

func appendRuleToFile(path, header, rule string) (bool, error) {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return false, errors.New("empty rule")
	}
	line := rule
	if !strings.HasPrefix(line, "- ") {
		line = "- " + line
	}
	existing, _ := os.ReadFile(path)
	if hasExactRuleLine(string(existing), line) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("create rules directory: %w", err)
	}
	var b strings.Builder
	if trimmed := strings.TrimSpace(string(existing)); trimmed != "" {
		b.WriteString(trimmed)
		b.WriteByte('\n')
	} else {
		b.WriteString(header)
	}
	b.WriteString(line)
	b.WriteByte('\n')
	if err := writeFileAtomic(path, []byte(b.String())); err != nil {
		return false, err
	}
	return true, nil
}

func hasExactRuleLine(content, targetLine string) bool {
	want := strings.TrimSpace(targetLine)
	wantBare := strings.TrimSpace(strings.TrimPrefix(want, "- "))
	for ln := range strings.SplitSeq(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(ln)
		if trim == "" {
			continue
		}
		if trim == want || strings.TrimSpace(strings.TrimPrefix(trim, "- ")) == wantBare {
			return true
		}
	}
	return false
}

// ClearRepoRules removes persistent rules for the repository.
func ClearRepoRules(r RepoInfo) error {
	err := os.Remove(RepoRulesPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

type localRuleEntry struct {
	label string
	body  string
}

// discoverGlobalRules finds user-level rule files on the local machine:
//   - ~/.config/orbit/rules/global.md and global-*.md
//   - ~/.gemini/GEMINI.md
//   - ~/.claude/CLAUDE.md
//   - ~/.codex/AGENTS.md
//   - ~/.agents/rules/*.md
//   - ~/.cursor/rules/*.mdc and *.md (only rules with alwaysApply: true or no globs/alwaysApply restriction)
func discoverGlobalRules() []localRuleEntry {
	if os.Getenv("ORBIT_NO_GLOBAL_RULES") == "1" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}

	var out []localRuleEntry
	seen := map[string]bool{}
	addFile := func(p string, checkFrontmatter bool) {
		clean := filepath.Clean(p)
		if seen[clean] {
			return
		}
		seen[clean] = true
		b, err := os.ReadFile(clean)
		if err != nil {
			return
		}
		raw := strings.TrimSpace(string(b))
		if raw == "" {
			return
		}
		body := raw
		if checkFrontmatter {
			ok, stripped := parseRuleFrontmatter(raw)
			if !ok {
				return
			}
			body = stripped
		}
		if body == "" {
			return
		}
		label := clean
		if strings.HasPrefix(clean, home+string(filepath.Separator)) {
			label = "~" + clean[len(home):]
		}
		out = append(out, localRuleEntry{
			label: label,
			body:  runner.TruncateMiddle(body, 4*1024),
		})
	}

	// 1. Orbit global rules (~/.config/orbit/rules/global.md, global-*.md)
	if rulesDir := RulesDir(); rulesDir != "" {
		addFile(filepath.Join(rulesDir, "global.md"), false)
		if ents, err := os.ReadDir(rulesDir); err == nil {
			var names []string
			for _, ent := range ents {
				if ent.IsDir() {
					continue
				}
				n := ent.Name()
				if strings.HasPrefix(n, "global-") && strings.HasSuffix(strings.ToLower(n), ".md") {
					names = append(names, n)
				}
			}
			sort.Strings(names)
			for _, n := range names {
				addFile(filepath.Join(rulesDir, n), false)
			}
		}
	}

	// 2. Standard single-file global instruction files across local AI CLIs
	for _, rel := range []string{
		filepath.Join(".gemini", "GEMINI.md"),
		filepath.Join(".claude", "CLAUDE.md"),
		filepath.Join(".codex", "AGENTS.md"),
	} {
		addFile(filepath.Join(home, rel), false)
	}

	// 3. Directory-based local rules (~/.agents/rules/*.md, ~/.cursor/rules/*.{mdc,md})
	scanRuleDir := func(dir string, checkFrontmatter bool) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		var names []string
		for _, ent := range ents {
			if ent.IsDir() {
				continue
			}
			low := strings.ToLower(ent.Name())
			if strings.HasSuffix(low, ".md") || strings.HasSuffix(low, ".mdc") {
				names = append(names, ent.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			addFile(filepath.Join(dir, n), checkFrontmatter)
		}
	}
	scanRuleDir(filepath.Join(home, ".agents", "rules"), true)
	scanRuleDir(filepath.Join(home, ".cursor", "rules"), true)

	return out
}

// parseRuleFrontmatter inspects optional YAML frontmatter (`--- ... ---`) in
// .mdc/.md rule files. It returns apply=true if the rule should always apply
// (alwaysApply: true, or no alwaysApply/globs restriction), along with the
// markdown body stripped of frontmatter.
func parseRuleFrontmatter(raw string) (apply bool, body string) {
	if !strings.HasPrefix(raw, "---") {
		return true, raw
	}
	rest := strings.TrimPrefix(raw, "---")
	if !strings.HasPrefix(rest, "\n") && !strings.HasPrefix(rest, "\r\n") {
		return true, raw
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return true, raw
	}

	hasAlwaysApply := false
	alwaysApply := false
	hasGlobs := false
	for _, ln := range lines[1:endIdx] {
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.Trim(strings.TrimSpace(v), `"'`)
		switch key {
		case "alwaysapply":
			hasAlwaysApply = true
			alwaysApply = strings.EqualFold(val, "true")
		case "globs":
			if val != "" && val != "[]" {
				hasGlobs = true
			}
		}
	}
	if hasAlwaysApply && !alwaysApply {
		return false, ""
	}
	if !hasAlwaysApply && hasGlobs {
		return false, ""
	}
	return true, strings.TrimSpace(strings.Join(lines[endIdx+1:], "\n"))
}

// GlobalRuleFiles returns the display labels of auto-discovered local user
// rule files (e.g. ~/.cursor/rules/00-caveman-style.mdc).
func GlobalRuleFiles() []string {
	entries := discoverGlobalRules()
	if len(entries) == 0 {
		return nil
	}
	labels := make([]string, 0, len(entries))
	for _, e := range entries {
		labels = append(labels, e.label)
	}
	return labels
}

// LoadGlobalRules reads all auto-discovered user-level local rules.
func LoadGlobalRules() string {
	return LoadGlobalRulesForTask("")
}

// LoadGlobalRulesForTask reads user-level local rules while skipping domain-specific
// rules (e.g., GitLab MR review or Playwright browser rules) that are unrelated
// to task, saving thousands of context tokens per turn and keeping the model focused.
func LoadGlobalRulesForTask(task string) string {
	entries := discoverGlobalRules()
	if len(entries) == 0 {
		return ""
	}
	var sections []string
	for _, e := range entries {
		if !ruleRelevantToTask(e.label, e.body, task) {
			continue
		}
		sections = append(sections, "### "+e.label+"\n"+e.body)
	}
	if len(sections) == 0 {
		return ""
	}
	combined := strings.Join(sections, "\n\n")
	return "# LOCAL USER RULES (auto-loaded)\n" + runner.TruncateMiddle(combined, 12*1024)
}

func ruleRelevantToTask(label, body, task string) bool {
	if strings.TrimSpace(task) == "" {
		return true
	}
	lowTask := strings.ToLower(task)
	lowName := strings.ToLower(label)
	lowHead := strings.ToLower(body)
	if len(lowHead) > 240 {
		lowHead = lowHead[:240]
	}

	// Skip GitLab/PR/MR review rules unless the task is about MR/PR review.
	if strings.Contains(lowName, "gitlab") || strings.Contains(lowName, "mr-review") || strings.Contains(lowName, "pr-review") ||
		strings.Contains(lowHead, "gitlab mr review") {
		return containsAnyToken(lowTask, "gitlab", "glab", "merge request", "pull request", "mr this", "pr this", "review mr", "review pr", "mr ", "pr ")
	}

	// Skip browser/E2E validation rules (Playwright/Cypress) for pure CLI/backend tasks.
	if strings.Contains(lowName, "playwright") || strings.Contains(lowName, "cypress") || strings.Contains(lowName, "selenium") {
		return containsAnyToken(lowTask, "playwright", "cypress", "browser", "web", "html", "css", "frontend", "react", "vue", "next", "svelte", "dashboard", "dom", "e2e", "landing page", "website")
	}

	return true
}

func containsAnyToken(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// ExpandContextMentions appends live context blocks for smart mentions
// (@diff, @staged, @verify) found in prompt, applying RTK compression when enabled.
func (e *Engine) ExpandContextMentions(prompt string) string {
	var extra []string
	repo := e.Repo()
	totalRedacted := 0

	if mentionDiffRe.MatchString(prompt) {
		if d := strings.TrimSpace(GitDiff(repo.Cwd)); d != "" {
			var n int
			d, n = RedactSecrets(d)
			totalRedacted += n
			d = e.compressIfEnabled("git diff", d)
			extra = append(extra, "# CONTEXT @diff (working tree)\n```diff\n"+runner.TruncateMiddle(d, 24*1024)+"\n```")
		} else {
			extra = append(extra, "# CONTEXT @diff\n(no working tree diff)")
		}
	}
	if mentionStagedRe.MatchString(prompt) {
		if out, err := gitOut(repo.Cwd, "diff", "--cached"); err == nil && strings.TrimSpace(out) != "" {
			var n int
			out, n = RedactSecrets(out)
			totalRedacted += n
			out = e.compressIfEnabled("git diff --cached", out)
			extra = append(extra, "# CONTEXT @staged (git diff --cached)\n```diff\n"+runner.TruncateMiddle(out, 24*1024)+"\n```")
		} else {
			extra = append(extra, "# CONTEXT @staged\n(no staged changes)")
		}
	}
	if mentionVerifyRe.MatchString(prompt) {
		e.mu.Lock()
		vout := strings.TrimSpace(e.lastVerifyOut)
		e.mu.Unlock()
		if vout != "" {
			var n int
			vout, n = RedactSecrets(vout)
			totalRedacted += n
			vout = e.compressIfEnabled("verify", vout)
			extra = append(extra, "# CONTEXT @verify (last verification output)\n```\n"+runner.TruncateMiddle(vout, 12*1024)+"\n```")
		} else {
			extra = append(extra, "# CONTEXT @verify\n(no verification result in this session yet)")
		}
	}
	if totalRedacted > 0 {
		e.info(LWarn, "🔒 Redacted %d potential secret(s) from context mentions.", totalRedacted)
	}
	if len(extra) == 0 {
		return prompt
	}
	return prompt + "\n\n" + strings.Join(extra, "\n\n")
}

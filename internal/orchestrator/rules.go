package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"orbit/internal/runner"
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
	return "# ATURAN KOREKSI PER-REPO (/remember)\n" + runner.TruncateMiddle(txt, 12*1024)
}

// AddRepoRule appends a persistent correction rule for the repository.
func AddRepoRule(r RepoInfo, rule string) error {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return errors.New("aturan kosong")
	}
	p := RepoRulesPath(r)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("buat direktori rules: %w", err)
	}
	existing, _ := os.ReadFile(p)
	var b strings.Builder
	if trimmed := strings.TrimSpace(string(existing)); trimmed != "" {
		b.WriteString(trimmed)
		b.WriteByte('\n')
	} else {
		fmt.Fprintf(&b, "# Rules for %s (%s)\n\n", r.Name, r.Cwd)
	}
	if !strings.HasPrefix(rule, "- ") {
		b.WriteString("- ")
	}
	b.WriteString(rule)
	b.WriteByte('\n')
	return writeFileAtomic(p, []byte(b.String()))
}

// ClearRepoRules removes persistent rules for the repository.
func ClearRepoRules(r RepoInfo) error {
	err := os.Remove(RepoRulesPath(r))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ExpandContextMentions appends live context blocks for smart mentions
// (@diff, @staged, @verify) found in prompt, applying RTK compression when enabled.
func (e *Engine) ExpandContextMentions(prompt string) string {
	var extra []string
	repo := e.Repo()

	if mentionDiffRe.MatchString(prompt) {
		if d := strings.TrimSpace(GitDiff(repo.Cwd)); d != "" {
			d = e.compressIfEnabled("git diff", d)
			extra = append(extra, "# KONTEKS @diff (working tree)\n```diff\n"+runner.TruncateMiddle(d, 24*1024)+"\n```")
		} else {
			extra = append(extra, "# KONTEKS @diff\n(tidak ada diff pada working tree)")
		}
	}
	if mentionStagedRe.MatchString(prompt) {
		if out, err := gitOut(repo.Cwd, "diff", "--cached"); err == nil && strings.TrimSpace(out) != "" {
			out = e.compressIfEnabled("git diff --cached", out)
			extra = append(extra, "# KONTEKS @staged (git diff --cached)\n```diff\n"+runner.TruncateMiddle(out, 24*1024)+"\n```")
		} else {
			extra = append(extra, "# KONTEKS @staged\n(tidak ada perubahan staged)")
		}
	}
	if mentionVerifyRe.MatchString(prompt) {
		e.mu.Lock()
		vout := strings.TrimSpace(e.lastVerifyOut)
		e.mu.Unlock()
		if vout != "" {
			vout = e.compressIfEnabled("verify", vout)
			extra = append(extra, "# KONTEKS @verify (hasil verifikasi terakhir)\n```\n"+runner.TruncateMiddle(vout, 12*1024)+"\n```")
		} else {
			extra = append(extra, "# KONTEKS @verify\n(belum ada hasil verifikasi pada sesi ini)")
		}
	}
	if len(extra) == 0 {
		return prompt
	}
	return prompt + "\n\n" + strings.Join(extra, "\n\n")
}

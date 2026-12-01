package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"orbit/internal/runner"
)

// ErrRateLimited signals that agy reported a rate limit / quota exhaustion.
var ErrRateLimited = errors.New("rate limit / kuota habis")

// ErrToolLoop signals that the stream watchdog detected a repetitive tool loop.
var ErrToolLoop = errors.New("watchdog: tool call berulang tanpa progres")

var rateLimitRe = regexp.MustCompile(`(?i)(\b429\b|rate[\s_-]?limit(ed|s)?|resource[\s_-]?exhausted|too many requests|quota[\s_-]*(exceeded|exhausted|reached|limit)|exceeded[^.\n]{0,40}quota|usage[\s_-]?limit|out of (credits|quota)|capacity (exceeded|exhausted))`)

// LooksRateLimited checks a diagnostic string (stderr / error text).
func LooksRateLimited(s string) bool { return rateLimitRe.MatchString(s) }

// IsRateLimited inspects a finished run. Only diagnostics are considered
// (stderr, error fields, non-success status) — never the model's normal
// response, so code that merely mentions "rate limit" can't trigger a pause.
func IsRateLimited(res runner.Result, err error) bool {
	if res.Canceled && !errors.Is(err, ErrRateLimited) {
		return false
	}
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	if res.OK() {
		return false
	}
	return LooksRateLimited(res.Diagnostics())
}

// Verdicts.
const (
	VerdictApprove        = "APPROVE"
	VerdictRequestChanges = "REQUEST_CHANGES"
	VerdictUnknown        = "UNKNOWN"
)

var verdictRe = regexp.MustCompile(`(?i)VERDICT\s*[:=]\s*\**\s*(APPROVE[D]?|REQUEST[_\s-]?CHANGES)`)
var severeRe = regexp.MustCompile(`(?i)\[(BLOCKER|MAJOR)\]`)

// ParseVerdict extracts the reviewer verdict. The first non-empty line is
// authoritative; otherwise the first 10 lines are searched. An APPROVE that
// still lists BLOCKER/MAJOR findings is downgraded to REQUEST_CHANGES.
func ParseVerdict(resp string) (verdict string, body string) {
	lines := strings.Split(strings.ReplaceAll(resp, "\r", ""), "\n")
	idx := -1
	checked := 0
	for i, ln := range lines {
		clean := strings.Trim(strings.TrimSpace(ln), "*`#> _")
		if clean == "" {
			continue
		}
		checked++
		if m := verdictRe.FindStringSubmatch(clean); m != nil {
			verdict = normalizeVerdict(m[1])
			idx = i
			break
		}
		if checked >= 10 {
			break
		}
	}
	if idx < 0 {
		return VerdictUnknown, strings.TrimSpace(resp)
	}
	body = strings.TrimSpace(strings.Join(lines[idx+1:], "\n"))
	if verdict == VerdictApprove && severeRe.MatchString(body) {
		verdict = VerdictRequestChanges
	}
	return verdict, body
}

func normalizeVerdict(v string) string {
	if strings.HasPrefix(strings.ToUpper(v), "APPROVE") {
		return VerdictApprove
	}
	return VerdictRequestChanges
}

// ExtractDoc returns the markdown document starting at heading (e.g.
// "# PLAN"), stripping chatter and wrapping code fences.
func ExtractDoc(resp, heading string) string {
	s := strings.TrimSpace(strings.ReplaceAll(resp, "\r", ""))
	if strings.HasPrefix(s, "```") {
		if nl := strings.Index(s, "\n"); nl >= 0 {
			s = s[nl+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if strings.EqualFold(strings.TrimSpace(ln), heading) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(ln)), strings.ToUpper(heading)+" ") {
			doc := strings.TrimSpace(strings.Join(lines[i:], "\n"))
			// drop a trailing unmatched fence
			if strings.Count(doc, "```")%2 == 1 && strings.HasSuffix(doc, "```") {
				doc = strings.TrimSpace(strings.TrimSuffix(doc, "```"))
			}
			return doc
		}
	}
	if s == "" {
		return heading + "\n\n(kosong)"
	}
	return heading + "\n\n" + s
}

// Model selection reasons.
const (
	reasonFirst    = "iterasi pertama → heavy"
	reasonMinor    = "perbaikan lint/test minor → fast"
	reasonEscalate = "fast gagal 2x berturut-turut → eskalasi heavy"
	reasonReview   = "temuan reviewer → heavy"
	reasonError    = "run sebelumnya error → heavy"
)

// PickModel implements the quota-saving strategy: heavy on the first
// iteration, fast for local lint/test fixes, back to heavy after the fast
// model failed twice in a row, and heavy for reviewer findings.
func PickModel(s *Session, heavy, fast string) (model string, reason string, isFast bool) {
	switch {
	case s.CompletedIter == 0 || s.LastFailure == "":
		return heavy, reasonFirst, false
	case s.LastFailure == "verify" && s.FastFails >= 2:
		return heavy, reasonEscalate, false
	case s.LastFailure == "verify":
		return fast, reasonMinor, true
	case s.LastFailure == "review":
		return heavy, reasonReview, false
	default:
		return heavy, reasonError, false
	}
}

// NeedsFreshConversation reports whether the coder conversation must be reset
// for iteration iter (anti context-bloat: every resetEvery iterations).
func NeedsFreshConversation(s *Session, iter, resetEvery int) bool {
	if s.ConvCoder == "" || s.ForceReset {
		return true
	}
	if resetEvery <= 0 {
		return false
	}
	return iter > 1 && (iter-1)%resetEvery == 0
}

// HashErrorLog returns a short deterministic hash of a failure log for
// stuck-loop detection.
func HashErrorLog(s string) string {
	norm := strings.Join(strings.Fields(s), " ")
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])[:16]
}

// SummarizeFailure produces a compact single-line summary of a failure log.
func SummarizeFailure(s string, maxLen int) string {
	for _, ln := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "###") || strings.HasPrefix(t, "$ ") {
			continue
		}
		return oneLineStr(t, maxLen)
	}
	return oneLineStr(s, maxLen)
}

// BuildCompactionHandoff constructs a structured compaction summary covering
// what has changed, failed approaches not to repeat, watchdog notes, and the
// latest error log.
func BuildCompactionHandoff(s *Session, cwd string) string {
	var b strings.Builder
	b.WriteString("### Yang Sudah Diubah (working tree)\n```\n")
	b.WriteString(GitDiffStat(cwd))
	b.WriteString("\n```\n")

	var failed []IterAttempt
	for _, a := range s.Attempts {
		if a.Outcome != "approve" {
			failed = append(failed, a)
		}
	}
	if len(failed) > 0 {
		b.WriteString("\n### Pendekatan Sebelumnya yang Gagal (JANGAN DIULANG)\n")
		for _, a := range failed {
			model := a.Model
			if model == "" {
				model = "-"
			}
			fmt.Fprintf(&b, "- Iterasi %d (`%s`, `%s`): %s", a.Iter, model, a.Outcome, a.Summary)
			if a.ErrHash != "" {
				fmt.Fprintf(&b, " [err:%s]", a.ErrHash[:min(8, len(a.ErrHash))])
			}
			b.WriteByte('\n')
		}
	}

	if note := strings.TrimSpace(s.CompactionNote); note != "" {
		b.WriteString("\n### Catatan Watchdog / Compaction\n")
		b.WriteString(note)
		b.WriteByte('\n')
	}

	fb := strings.TrimSpace(s.LastFeedback)
	if fb != "" {
		b.WriteString("\n### Error / Feedback Terakhir\n")
		b.WriteString(runner.TruncateMiddle(fb, capFeedback))
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

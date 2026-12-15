package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/runner"
)

// ErrRateLimited signals that agy reported a rate limit / quota exhaustion.
var ErrRateLimited = errors.New("rate limit / quota exhausted")

// ErrAuthFailed signals an authentication or permission failure (fail-fast;
// never retry or auto-rotate credentials).
var ErrAuthFailed = errors.New("authentication / permission error")

// ErrPolicyBlocked signals that the request/response was blocked by Gemini
// safety, content, or ToS policy (fail-fast; never retry or bypass).
var ErrPolicyBlocked = errors.New("content / safety policy blocked")

// ErrToolLoop signals that the stream watchdog detected a repetitive tool loop.
var ErrToolLoop = errors.New("watchdog: repeated tool calls without progress")

// RateLimitError wraps ErrRateLimited with an optional Retry-After cooldown and
// diagnostic detail.
type RateLimitError struct {
	RetryAfter time.Duration
	Detail     string
}

func (e *RateLimitError) Error() string {
	switch {
	case e.RetryAfter > 0 && e.Detail != "":
		return fmt.Sprintf("%s (retry after %s): %s", ErrRateLimited, e.RetryAfter, e.Detail)
	case e.RetryAfter > 0:
		return fmt.Sprintf("%s (retry after %s)", ErrRateLimited, e.RetryAfter)
	case e.Detail != "":
		return fmt.Sprintf("%s: %s", ErrRateLimited, e.Detail)
	default:
		return ErrRateLimited.Error()
	}
}

func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

var rateLimitRe = regexp.MustCompile(`(?i)(\b429\b|rate[\s_-]?limit(ed|s)?|resource[\s_-]?exhausted|too many requests|quota[\s_-]*(exceeded|exhausted|reached|limit)|exceeded[^.\n]{0,40}quota|usage[\s_-]?limit|out of (credits|quota)|capacity (exceeded|exhausted))`)

var authFailRe = regexp.MustCompile(`(?i)(\b401\b|\b403\b|unauthenticated|permission[\s_-]?denied|invalid[\s_-]?api[\s_-]?key|api[\s_-]?key[\s_-]*(invalid|expired|missing|revoked)|not[\s_-]?logged[\s_-]?in|login[\s_-]?required|credentials?[\s_-]*(expired|invalid|missing))`)

var retryAfterRe = regexp.MustCompile(`(?i)(?:retry[-_\s]?after\s*[:=]\s*|retry(?:Delay)?["']?\s*[:=]\s*["']?|retry\s+(?:after|in)\s+|try\s+again\s+in\s+)(\d+(?:\.\d+)?)\s*(ms|s|sec(?:ond)?s?|m|min(?:ute)?s?|h|hours?)?\b`)

var retryAfterHTTPDateRe = regexp.MustCompile(`(?i)retry[-_\s]?after\s*[:=]\s*([A-Za-z]{3},[^\n;]+)`)

var policyBlockRe = regexp.MustCompile(`(?i)(PROHIBITED_CONTENT|HARM_CATEGORY_[A-Z_]+|\bBLOCKLIST\b|\bSPII\b|\bRECITATION\b|(?:finish|block)_?reason["']?\s*[:=]\s*["']?(?:SAFETY|PROHIBITED_CONTENT|BLOCKLIST|RECITATION|SPII)|blocked (?:by|due to) (?:safety|content|policy)|content policy|safety filter|policy violation|(?:terms of service|tos) violation)`)

var nowFunc = time.Now

const maxRetryAfter = 24 * time.Hour

// LooksRateLimited checks a diagnostic string (stderr / error text).
func LooksRateLimited(s string) bool { return rateLimitRe.MatchString(s) }

// LooksAuthFailed checks a diagnostic string for authentication/permission errors.
func LooksAuthFailed(s string) bool { return authFailRe.MatchString(s) }

// LooksPolicyBlocked checks a diagnostic string for safety/content/policy blocks.
func LooksPolicyBlocked(s string) bool { return policyBlockRe.MatchString(s) }

// ParseRetryAfter extracts a positive Retry-After / retryDelay duration from
// diagnostic text (e.g. "Retry-After: 30", "retryDelay: 1.5s", "try again in 2m",
// or an HTTP-date Retry-After header), capped at 24h.
func ParseRetryAfter(s string) (time.Duration, bool) {
	if m := retryAfterRe.FindStringSubmatch(s); len(m) >= 2 {
		val, err := strconv.ParseFloat(m[1], 64)
		if err != nil || val <= 0 {
			return 0, false
		}
		unit := strings.ToLower(m[2])
		unitDur := time.Second
		switch {
		case unit == "ms":
			unitDur = time.Millisecond
		case strings.HasPrefix(unit, "m") && unit != "ms":
			unitDur = time.Minute
		case strings.HasPrefix(unit, "h"):
			unitDur = time.Hour
		}
		d := time.Duration(val * float64(unitDur))
		if d < time.Millisecond {
			d = time.Millisecond
		}
		if d > maxRetryAfter {
			d = maxRetryAfter
		}
		return d, true
	}

	if m := retryAfterHTTPDateRe.FindStringSubmatch(s); len(m) >= 2 {
		raw := strings.TrimSpace(m[1])
		for _, layout := range []string{time.RFC1123, time.RFC1123Z, time.RFC850, time.ANSIC} {
			if t, err := time.Parse(layout, raw); err == nil {
				d := t.Sub(nowFunc())
				if d <= 0 {
					return 0, false
				}
				if d > maxRetryAfter {
					d = maxRetryAfter
				}
				return d, true
			}
		}
	}
	return 0, false
}

// NextBackoff returns exponential backoff (2s * 2^attempt, capped at 60s),
// respecting retryAfter as a strict minimum floor when positive.
func NextBackoff(attempt int, retryAfter time.Duration) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 5 {
		attempt = 5
	}
	d := 2 * time.Second * (1 << attempt)
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	if retryAfter > d {
		return retryAfter
	}
	return d
}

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

// IsAuthFailed inspects a finished run for authentication/permission errors.
// Only diagnostics are considered, never the model's normal response.
func IsAuthFailed(res runner.Result, err error) bool {
	if errors.Is(err, ErrAuthFailed) {
		return true
	}
	if err != nil && LooksAuthFailed(err.Error()) {
		return true
	}
	if res.OK() {
		return false
	}
	return LooksAuthFailed(res.Diagnostics())
}

// IsPolicyBlocked inspects a finished run for safety/content/ToS policy blocks.
// Only diagnostics are considered, and never when res.OK() is true.
func IsPolicyBlocked(res runner.Result, err error) bool {
	if res.OK() {
		return false
	}
	if errors.Is(err, ErrPolicyBlocked) {
		return true
	}
	if err != nil && LooksPolicyBlocked(err.Error()) {
		return true
	}
	return LooksPolicyBlocked(res.Diagnostics())
}

// IsFailFastError reports whether err must abort retries/fallbacks immediately
// without model rotation, conversation retry, or iteration retry.
func IsFailFastError(err error) bool {
	return errors.Is(err, runner.ErrToSGuardrail) ||
		errors.Is(err, ErrAuthFailed) ||
		errors.Is(err, ErrPolicyBlocked)
}

// Verdicts.
const (
	VerdictApprove        = "APPROVE"
	VerdictRequestChanges = "REQUEST_CHANGES"
	VerdictUnknown        = "UNKNOWN"
)

var verdictRe = regexp.MustCompile(`(?i)VERDICT\s*[:=]\s*\**\s*(APPROVE[D]?|REQUEST[_\s-]?CHANGES)`)
var severeRe = regexp.MustCompile(`(?i)\[(BLOCKER|MAJOR)\]`)
var negatedSeverePhraseRe = regexp.MustCompile(`(?i)\b(?:no|none|zero|without|0)\s+(?:\w+\s+){0,2}\[(?:BLOCKER|MAJOR)\](?:\s*(?:or|and|/|,)\s*\[(?:BLOCKER|MAJOR)\])*`)

func hasSevereFinding(body string) bool {
	for _, ln := range strings.Split(body, "\n") {
		if !severeRe.MatchString(ln) {
			continue
		}
		cleaned := negatedSeverePhraseRe.ReplaceAllString(ln, "")
		if severeRe.MatchString(cleaned) {
			return true
		}
	}
	return false
}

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
	if verdict == VerdictApprove && hasSevereFinding(body) {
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
		return heading + "\n\n(empty)"
	}
	return heading + "\n\n" + s
}

// Model selection reasons.
const (
	reasonFirst         = "first iteration → heavy"
	reasonEconomyFirst  = "economy mode: first iteration → fast"
	reasonCoderExplicit = "explicit coder_model override"
	reasonMinor         = "minor lint/test fix → fast"
	reasonEscalate      = "fast failed 2x in a row → escalate to heavy"
	reasonReview        = "reviewer findings → heavy"
	reasonError         = "previous run errored → heavy"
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

// PickModelForConfig selects the coder model honoring cfg.CoderModel (explicit
// override) and cfg.EconomyMode: when EconomyMode is enabled (without an
// explicit CoderModel), the first coding iteration starts on FastModel and
// automatically escalates to HeavyModel via PickModel on reviewer rejection,
// coder errors, or repeated verifier failures.
func PickModelForConfig(s *Session, cfg Config) (model string, reason string, isFast bool) {
	if cm := strings.TrimSpace(cfg.CoderModel); cm != "" {
		return cm, reasonCoderExplicit, cm == cfg.FastModel
	}
	if cfg.EconomyMode && (s.CompletedIter == 0 || s.LastFailure == "") {
		return cfg.FastModel, reasonEconomyFirst, true
	}
	return PickModel(s, cfg.HeavyModel, cfg.FastModel)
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
	if s.CoderConvIter > 0 {
		return iter-s.CoderConvIter >= resetEvery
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
	b.WriteString("### Current Changes (working tree)\n```\n")
	b.WriteString(GitDiffStat(cwd))
	b.WriteString("\n```\n")

	var failed []IterAttempt
	for _, a := range s.Attempts {
		if a.Outcome != "approve" {
			failed = append(failed, a)
		}
	}
	if len(failed) > 0 {
		b.WriteString("\n### Previous Failed Approaches (DO NOT REPEAT)\n")
		for _, a := range failed {
			model := a.Model
			if model == "" {
				model = "-"
			}
			fmt.Fprintf(&b, "- Iteration %d (`%s`, `%s`): %s", a.Iter, model, a.Outcome, a.Summary)
			if a.ErrHash != "" {
				fmt.Fprintf(&b, " [err:%s]", a.ErrHash[:min(8, len(a.ErrHash))])
			}
			b.WriteByte('\n')
		}
	}

	if note := strings.TrimSpace(s.CompactionNote); note != "" {
		b.WriteString("\n### Watchdog / Compaction Notes\n")
		b.WriteString(note)
		b.WriteByte('\n')
	}

	fb := strings.TrimSpace(s.LastFeedback)
	if fb != "" {
		b.WriteString("\n### Last Error / Feedback\n")
		b.WriteString(runner.TruncateMiddle(fb, capFeedback))
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

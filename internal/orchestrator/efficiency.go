package orchestrator

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Token efficiency classification verdicts.
const (
	EfficiencyIrit   = "IRIT"
	EfficiencyNormal = "NORMAL"
	EfficiencyBoros  = "BOROS"
)

// EfficiencyOptions provides contextual metadata for evaluating token efficiency.
type EfficiencyOptions struct {
	Mode             ExecMode
	Iterations       int
	FailedIterations int
	Caveman          string
	Effort           string
	TokenCompress    bool
	EconomyMode      bool
	PinnedCount      int
	HeavyModel       string
	FastModel        string
}

// EfficiencyReport is the structured, deterministic local evaluation of token
// consumption for a session or single turn (0 extra LLM tokens).
type EfficiencyReport struct {
	Verdict            string   `json:"verdict"`
	Score              int      `json:"score"`
	Mode               string   `json:"mode"`
	TotalTokens        int      `json:"total_tokens"`
	InputTokens        int      `json:"input_tokens"`
	OutputTokens       int      `json:"output_tokens"`
	ThinkingTokens     int      `json:"thinking_tokens"`
	CacheReadTokens    int      `json:"cache_read_tokens,omitempty"`
	SavedTokens        int      `json:"saved_tokens"`
	CacheHitPct        float64  `json:"cache_hit_pct,omitempty"`
	ThinkingPct        float64  `json:"thinking_pct,omitempty"`
	Iterations         int      `json:"iterations,omitempty"`
	FailedIterations   int      `json:"failed_iterations,omitempty"`
	BaselineAvgTokens  int      `json:"baseline_avg_tokens,omitempty"`
	DeltaVsBaselinePct float64  `json:"delta_vs_baseline_pct,omitempty"`
	TopRole            string   `json:"top_role,omitempty"`
	TopRoleTokens      int      `json:"top_role_tokens,omitempty"`
	TopModel           string   `json:"top_model,omitempty"`
	TopModelTokens     int      `json:"top_model_tokens,omitempty"`
	Reasons            []string `json:"reasons,omitempty"`
	Suggestions        []string `json:"suggestions,omitempty"`
}

func modeTokenBudgets(mode ExecMode) (iritMax, normalMax int) {
	switch mode {
	case ModeDirect:
		return 15_000, 45_000
	case ModeAsk:
		return 10_000, 30_000
	default: // ModeLoop
		return 50_000, 150_000
	}
}

func usageTotalTokens(u UsageStats) int {
	if u.TotalTokens > 0 {
		return u.TotalTokens
	}
	return u.InputTokens + u.OutputTokens + u.ThinkingTokens
}

func topUsageBucket(m map[string]UsageStats) (string, int) {
	var bestKey string
	var bestTok int
	for k, u := range m {
		tok := usageTotalTokens(u)
		if tok <= 0 {
			continue
		}
		if tok > bestTok || (tok == bestTok && (bestKey == "" || k < bestKey)) {
			bestKey = k
			bestTok = tok
		}
	}
	return bestKey, bestTok
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

// EvaluateTokenEfficiency scores token consumption (0-100) and classifies it as
// IRIT, NORMAL, or BOROS along with waste diagnosis and concrete suggestions.
func EvaluateTokenEfficiency(sess SessionTelemetry, global GlobalStats, opts EfficiencyOptions) EfficiencyReport {
	mode := opts.Mode
	if mode == "" {
		mode = ModeLoop
	}
	total := usageTotalTokens(sess.Total)
	saved := sess.RTKSavedTokens + sess.CavemanEstSaved

	rep := EfficiencyReport{
		Verdict:          EfficiencyIrit,
		Score:            100,
		Mode:             string(mode),
		TotalTokens:      total,
		InputTokens:      sess.Total.InputTokens,
		OutputTokens:     sess.Total.OutputTokens,
		ThinkingTokens:   sess.Total.ThinkingTokens,
		CacheReadTokens:  sess.Total.CacheReadTokens,
		SavedTokens:      saved,
		Iterations:       opts.Iterations,
		FailedIterations: opts.FailedIterations,
	}
	if total <= 0 {
		return rep
	}

	rep.ThinkingPct = round1(float64(sess.Total.ThinkingTokens) * 100.0 / float64(total))
	if sess.Total.InputTokens > 0 {
		rep.CacheHitPct = round1(float64(sess.Total.CacheReadTokens) * 100.0 / float64(sess.Total.InputTokens))
	}
	rep.TopRole, rep.TopRoleTokens = topUsageBucket(sess.ByRole)
	rep.TopModel, rep.TopModelTokens = topUsageBucket(sess.ByModel)

	// Historical baseline comparison only when >= 3 sessions exist.
	if n := global.SessionsCount(); n >= 3 && global.Total.TotalTokens > 0 {
		avg := global.Total.TotalTokens / n
		if avg > 0 {
			rep.BaselineAvgTokens = avg
			rep.DeltaVsBaselinePct = round1(float64(total-avg) * 100.0 / float64(avg))
		}
	}

	iritMax, normalMax := modeTokenBudgets(mode)
	score := 100
	var reasons []string

	if total > normalMax {
		score -= 35
		reasons = append(reasons, fmt.Sprintf("Total token (%d) melebihi ambang boros mode %s (>%d)", total, mode, normalMax))
	} else if total > iritMax {
		score -= 15
		reasons = append(reasons, fmt.Sprintf("Total token (%d) di atas ambang irit mode %s (>%d)", total, mode, iritMax))
	}

	if rep.BaselineAvgTokens > 0 && rep.DeltaVsBaselinePct > 35 {
		score -= 15
		reasons = append(reasons, fmt.Sprintf("Konsumsi +%.1f%% di atas rata-rata historis (%d tok)", rep.DeltaVsBaselinePct, rep.BaselineAvgTokens))
	}

	thinkingHigh := rep.ThinkingPct >= 45
	if thinkingHigh {
		score -= 20
		reasons = append(reasons, fmt.Sprintf("Porsi thinking tokens tinggi (%.1f%% dari total)", rep.ThinkingPct))
	}

	if opts.FailedIterations >= 2 {
		score -= 20
		reasons = append(reasons, fmt.Sprintf("Retry / iterasi gagal berulang (%dx)", opts.FailedIterations))
	}

	cacheLow := sess.Total.Calls >= 3 && (sess.Total.CacheReadTokens > 0 || sess.Total.InputTokens >= 40_000) && rep.CacheHitPct < 15
	if cacheLow {
		score -= 10
		reasons = append(reasons, fmt.Sprintf("Cache hit rendah (%.1f%% dari %d calls)", rep.CacheHitPct, sess.Total.Calls))
	}

	ioRatio := float64(sess.Total.InputTokens) / float64(max(1, sess.Total.OutputTokens))
	inputBloat := sess.Total.InputTokens >= 30_000 && ioRatio >= 25
	if inputBloat {
		score -= 15
		reasons = append(reasons, fmt.Sprintf("Konteks/prompt bloat (rasio input:output %.0f:1, input %d tok)", ioRatio, sess.Total.InputTokens))
	}

	heavyDom := false
	if opts.HeavyModel != "" && (opts.Iterations >= 2 || sess.Total.Calls >= 3) {
		if hm, ok := sess.ByModel[opts.HeavyModel]; ok {
			hmTok := usageTotalTokens(hm)
			if hmPct := hmTok * 100 / total; hmPct > 80 {
				heavyDom = true
				score -= 10
				reasons = append(reasons, fmt.Sprintf("Model berat %s mendominasi (%d%% total token)", opts.HeavyModel, hmPct))
			}
		}
	}

	score = max(0, min(100, score))
	rep.Score = score
	switch {
	case score >= 75:
		rep.Verdict = EfficiencyIrit
	case score >= 45:
		rep.Verdict = EfficiencyNormal
	default:
		rep.Verdict = EfficiencyBoros
	}
	rep.Reasons = reasons

	if rep.Verdict == EfficiencyBoros || len(reasons) > 0 {
		var suggestions []string
		addSug := func(s string) {
			if s == "" || len(suggestions) >= 3 || slices.Contains(suggestions, s) {
				return
			}
			suggestions = append(suggestions, s)
		}

		effLow := strings.ToLower(strings.TrimSpace(opts.Effort))
		cavLow := strings.ToLower(strings.TrimSpace(opts.Caveman))

		if thinkingHigh {
			if effLow == "medium" {
				addSug("Turunkan reasoning effort dengan `/effort low`")
			} else if effLow != "low" {
				addSug("Turunkan reasoning effort dengan `/effort medium` atau `/effort low`")
			}
		}
		if inputBloat || cacheLow {
			if opts.PinnedCount > 0 {
				addSug("Ringkas konteks dengan `/compact` atau kurangi file pinned via `/unpin`")
			} else {
				addSug("Ringkas konteks lebih awal dengan `/compact`")
			}
		}
		if !opts.TokenCompress {
			addSug("Aktifkan kompresi output/diff dengan `/compress on`")
		}
		if heavyDom && !opts.EconomyMode {
			addSug("Aktifkan mode hemat model dengan `/economy on`")
		}
		if cavLow == "" || cavLow == CavemanOff || cavLow == CavemanLite {
			addSug("Aktifkan output ringkas dengan `/caveman full` atau `/caveman ultra`")
		}

		if rep.Verdict == EfficiencyBoros {
			if effLow == "" || effLow == "high" || effLow == "xhigh" || effLow == "max" {
				addSug("Turunkan reasoning effort dengan `/effort medium` atau `/effort low`")
			}
			if !opts.EconomyMode {
				addSug("Aktifkan mode hemat model dengan `/economy on`")
			}
			if opts.PinnedCount > 0 {
				addSug("Ringkas konteks dengan `/compact` atau kurangi file pinned via `/unpin`")
			}
			if cavLow != CavemanUltra {
				addSug("Perketat verbosity output dengan `/caveman ultra`")
			}
			addSug("Ringkas konteks lebih awal dengan `/compact`")
		}
		rep.Suggestions = suggestions
	}

	return rep
}

func efficiencyBadge(verdict string) string {
	switch verdict {
	case EfficiencyIrit:
		return "🟢 IRIT"
	case EfficiencyBoros:
		return "🔴 BOROS"
	default:
		return "🟡 NORMAL"
	}
}

// FormatEfficiencyMarkdown renders a complete token efficiency report (for
// SUMMARY.md, TUI MarkdownMsg, and headless output).
func FormatEfficiencyMarkdown(r EfficiencyReport, sess SessionTelemetry) string {
	var b strings.Builder
	b.WriteString("### ⚡ Ringkasan Efisiensi Token\n\n")
	fmt.Fprintf(&b, "- **Verdict:** %s (**%d/100**) · **Mode:** `%s`\n", efficiencyBadge(r.Verdict), r.Score, r.Mode)
	fmt.Fprintf(&b, "- **Tokens:** %d total (in: %d · out: %d · thinking: %d [%.1f%%])\n",
		r.TotalTokens, r.InputTokens, r.OutputTokens, r.ThinkingTokens, r.ThinkingPct)
	if r.CacheReadTokens > 0 {
		fmt.Fprintf(&b, "- **Cache Read:** %d tok (%.1f%% hit)\n", r.CacheReadTokens, r.CacheHitPct)
	}
	if r.SavedTokens > 0 {
		fmt.Fprintf(&b, "- **Estimasi Penghematan (RTK + Caveman):** ~%d tok\n", r.SavedTokens)
	}
	if r.BaselineAvgTokens > 0 {
		sign := ""
		if r.DeltaVsBaselinePct > 0 {
			sign = "+"
		}
		fmt.Fprintf(&b, "- **Vs Rata-rata Historis:** %s%.1f%% (baseline: %d tok)\n", sign, r.DeltaVsBaselinePct, r.BaselineAvgTokens)
	}
	if r.TopRole != "" || r.TopModel != "" {
		var parts []string
		if r.TopRole != "" {
			parts = append(parts, fmt.Sprintf("role `%s` (%d tok)", r.TopRole, r.TopRoleTokens))
		}
		if r.TopModel != "" {
			parts = append(parts, fmt.Sprintf("model `%s` (%d tok)", r.TopModel, r.TopModelTokens))
		}
		fmt.Fprintf(&b, "- **Penyumbang Terbesar:** %s\n", strings.Join(parts, " · "))
	}
	b.WriteByte('\n')

	writeUsageTable(&b, "By Role", sess.ByRole, []string{"interviewer", "planner", "coder", "reviewer", "quick"})
	writeUsageTable(&b, "By Model", sess.ByModel, nil)

	if len(r.Reasons) > 0 {
		b.WriteString("**Penyebab / Diagnosis**\n")
		for _, rs := range r.Reasons {
			fmt.Fprintf(&b, "- %s\n", rs)
		}
		b.WriteByte('\n')
	}
	if len(r.Suggestions) > 0 {
		b.WriteString("**Saran Aksi**\n")
		for _, sg := range r.Suggestions {
			fmt.Fprintf(&b, "- %s\n", sg)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// FormatTurnEfficiencyLine formats a single compact status line for DIRECT/ASK
// turn completion.
func FormatTurnEfficiencyLine(r EfficiencyReport, model, effort string) string {
	effLabel := strings.TrimSpace(effort)
	if effLabel == "" {
		effLabel = "auto"
	}
	line := fmt.Sprintf("⚡ Tokens: %d (in:%d out:%d think:%d) · %s (%d/100)",
		r.TotalTokens, r.InputTokens, r.OutputTokens, r.ThinkingTokens, r.Verdict, r.Score)
	if model != "" {
		line += fmt.Sprintf(" · %s [effort:%s]", model, effLabel)
	}
	if r.Verdict == EfficiencyBoros && len(r.Suggestions) > 0 {
		line += " · Saran: " + r.Suggestions[0]
	}
	return line
}

func (e *Engine) efficiencyOptions(mode ExecMode) EfficiencyOptions {
	cfg := e.Config()
	s := e.session()
	if mode == "" {
		if s != nil && s.ExecMode != "" {
			mode = s.ExecMode
		} else {
			mode = e.ExecMode()
		}
	}
	var iters, failed int
	if s != nil && mode == ModeLoop {
		iters = max(s.CompletedIter, s.CurrentIter)
		for _, a := range s.Attempts {
			if a.Outcome != "approve" {
				failed++
			}
		}
	}
	return EfficiencyOptions{
		Mode:             mode,
		Iterations:       iters,
		FailedIterations: failed,
		Caveman:          cfg.Caveman,
		Effort:           cfg.Effort,
		TokenCompress:    cfg.TokenCompress,
		EconomyMode:      cfg.EconomyMode,
		PinnedCount:      len(e.PinnedFiles()),
		HeavyModel:       cfg.HeavyModel,
		FastModel:        cfg.FastModel,
	}
}

// SessionEfficiencyReport evaluates token efficiency for the active session
// (or engine-level telemetry when no loop session is active).
func (e *Engine) SessionEfficiencyReport() EfficiencyReport {
	return EvaluateTokenEfficiency(e.SessionTelemetrySnapshot(), LoadGlobalStats(), e.efficiencyOptions(""))
}

package orchestrator

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

// UsageStats tracks accumulated token counts, call count, and total duration.
type UsageStats struct {
	Calls           int   `json:"calls"`
	InputTokens     int   `json:"input_tokens"`
	OutputTokens    int   `json:"output_tokens"`
	ThinkingTokens  int   `json:"thinking_tokens"`
	CacheReadTokens int   `json:"cache_read_tokens,omitempty"`
	TotalTokens     int   `json:"total_tokens"`
	DurationMs      int64 `json:"duration_ms"`
}

func (u *UsageStats) add(usage *runner.Usage, dur time.Duration) {
	u.Calls++
	u.DurationMs += dur.Milliseconds()
	if usage == nil {
		return
	}
	u.InputTokens += usage.InputTokens
	u.OutputTokens += usage.OutputTokens
	u.ThinkingTokens += usage.ThinkingTokens
	u.CacheReadTokens += usage.CacheReadTokens
	tot := usage.TotalTokens
	if tot == 0 {
		tot = usage.InputTokens + usage.OutputTokens + usage.ThinkingTokens
	}
	u.TotalTokens += tot
}

// SessionTelemetry records per-role, per-model, and token-optimization savings
// for a single session (persisted inside state.json).
type SessionTelemetry struct {
	Total           UsageStats            `json:"total"`
	ByRole          map[string]UsageStats `json:"by_role,omitempty"`
	ByModel         map[string]UsageStats `json:"by_model,omitempty"`
	RTKSavedBytes   int                   `json:"rtk_saved_bytes,omitempty"`
	RTKSavedTokens  int                   `json:"rtk_saved_tokens,omitempty"`
	CavemanEstSaved int                   `json:"caveman_est_saved_tokens,omitempty"`
}

// Clone returns a deep copy of SessionTelemetry.
func (t SessionTelemetry) Clone() SessionTelemetry {
	cp := t
	if len(t.ByRole) > 0 {
		cp.ByRole = make(map[string]UsageStats, len(t.ByRole))
		for k, v := range t.ByRole {
			cp.ByRole[k] = v
		}
	}
	if len(t.ByModel) > 0 {
		cp.ByModel = make(map[string]UsageStats, len(t.ByModel))
		for k, v := range t.ByModel {
			cp.ByModel[k] = v
		}
	}
	return cp
}

// RecordCall adds one agent invocation's usage and duration into the telemetry.
func (t *SessionTelemetry) RecordCall(role, model string, usage *runner.Usage, dur time.Duration, cavemanLevel string) int {
	if t.ByRole == nil {
		t.ByRole = map[string]UsageStats{}
	}
	if t.ByModel == nil {
		t.ByModel = map[string]UsageStats{}
	}
	t.Total.add(usage, dur)

	if role != "" {
		rs := t.ByRole[role]
		rs.add(usage, dur)
		t.ByRole[role] = rs
	}
	if model != "" {
		ms := t.ByModel[model]
		ms.add(usage, dur)
		t.ByModel[model] = ms
	}
	saved := 0
	if usage != nil && usage.OutputTokens > 0 {
		saved = EstimateCavemanSavings(usage.OutputTokens, cavemanLevel)
		t.CavemanEstSaved += saved
	}
	return saved
}

// RecordRTKSavings adds bytes saved by RTK output compression.
func (t *SessionTelemetry) RecordRTKSavings(savedBytes int) int {
	if savedBytes <= 0 {
		return 0
	}
	t.RTKSavedBytes += savedBytes
	toks := savedBytes / 4
	t.RTKSavedTokens += toks
	return toks
}

// GlobalStats is persisted at ~/.local/share/orbit/stats.json across all repos.
type GlobalStats struct {
	UpdatedAt       time.Time             `json:"updated_at"`
	Total           UsageStats            `json:"total"`
	ByRole          map[string]UsageStats `json:"by_role,omitempty"`
	ByModel         map[string]UsageStats `json:"by_model,omitempty"`
	ByRepo          map[string]UsageStats `json:"by_repo,omitempty"`
	RTKSavedBytes   int                   `json:"rtk_saved_bytes,omitempty"`
	RTKSavedTokens  int                   `json:"rtk_saved_tokens"`
	CavemanEstSaved int                   `json:"caveman_est_saved_tokens"`
	SessionsSeen    map[string]bool       `json:"sessions_seen,omitempty"`
}

// SessionsCount returns the number of unique sessions recorded in GlobalStats.
func (g GlobalStats) SessionsCount() int {
	return len(g.SessionsSeen)
}

// NormalizeTelemetryRole maps prompts.Role to canonical telemetry role buckets
// (interviewer, planner, coder, reviewer, quick).
func NormalizeTelemetryRole(r prompts.Role) string {
	switch r {
	case prompts.Interviewer, prompts.GoalInterviewer, prompts.SpecRequest:
		return "interviewer"
	case prompts.Planner:
		return "planner"
	case prompts.Coder:
		return "coder"
	case prompts.Reviewer:
		return "reviewer"
	case prompts.Quick:
		return "quick"
	default:
		s := strings.TrimSpace(string(r))
		if s == "" {
			return "unknown"
		}
		return s
	}
}

// EstimateCavemanSavings estimates output tokens saved by Caveman terse mode
// relative to normal verbose responses.
func EstimateCavemanSavings(outputTokens int, level string) int {
	if outputTokens <= 0 {
		return 0
	}
	norm, ok := NormalizeCaveman(level)
	if !ok || norm == CavemanOff {
		return 0
	}
	switch norm {
	case CavemanLite:
		// ~25% reduction => saved ≈ output * (0.25 / 0.75) = output / 3
		return outputTokens / 3
	case CavemanFull:
		// ~50% reduction => saved ≈ output * (0.50 / 0.50) = output
		return outputTokens
	case CavemanUltra:
		// ~65% reduction => saved ≈ output * (0.65 / 0.35) ≈ 1.85 * output
		return (outputTokens * 185) / 100
	default:
		return 0
	}
}

var statsFileMu sync.Mutex

// LoadGlobalStats reads ~/.local/share/orbit/stats.json (returning an empty
// initialized struct if the file does not exist yet).
func LoadGlobalStats() GlobalStats {
	statsFileMu.Lock()
	defer statsFileMu.Unlock()
	return loadGlobalStatsLocked()
}

func loadGlobalStatsLocked() GlobalStats {
	g := GlobalStats{
		ByRole:       map[string]UsageStats{},
		ByModel:      map[string]UsageStats{},
		ByRepo:       map[string]UsageStats{},
		SessionsSeen: map[string]bool{},
	}
	b, err := os.ReadFile(StatsPath())
	if err != nil {
		return g
	}
	_ = json.Unmarshal(b, &g)
	if g.ByRole == nil {
		g.ByRole = map[string]UsageStats{}
	}
	if g.ByModel == nil {
		g.ByModel = map[string]UsageStats{}
	}
	if g.ByRepo == nil {
		g.ByRepo = map[string]UsageStats{}
	}
	if g.SessionsSeen == nil {
		g.SessionsSeen = map[string]bool{}
	}
	return g
}

func saveGlobalStatsLocked(g GlobalStats) error {
	p := StatsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	g.UpdatedAt = time.Now()
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, b)
}

func recordGlobalCall(repoPath, sessionID, role, model string, usage *runner.Usage, dur time.Duration, cavemanSaved int) {
	statsFileMu.Lock()
	defer statsFileMu.Unlock()
	g := loadGlobalStatsLocked()
	g.Total.add(usage, dur)
	if role != "" {
		rs := g.ByRole[role]
		rs.add(usage, dur)
		g.ByRole[role] = rs
	}
	if model != "" {
		ms := g.ByModel[model]
		ms.add(usage, dur)
		g.ByModel[model] = ms
	}
	if repoPath != "" {
		rps := g.ByRepo[repoPath]
		rps.add(usage, dur)
		g.ByRepo[repoPath] = rps
	}
	g.CavemanEstSaved += cavemanSaved
	if sessionID != "" {
		g.SessionsSeen[sessionID] = true
	}
	_ = saveGlobalStatsLocked(g)
}

func recordGlobalRTKSavings(savedBytes int) {
	if savedBytes <= 0 {
		return
	}
	statsFileMu.Lock()
	defer statsFileMu.Unlock()
	g := loadGlobalStatsLocked()
	g.RTKSavedBytes += savedBytes
	g.RTKSavedTokens += savedBytes / 4
	_ = saveGlobalStatsLocked(g)
}

// recordTelemetry updates active session telemetry, engine telemetry, and
// global ~/.local/share/orbit/stats.json.
func (e *Engine) recordTelemetry(role prompts.Role, model string, usage *runner.Usage, dur time.Duration, cavemanLevel string) {
	roleKey := NormalizeTelemetryRole(role)
	var sessID string
	var cavemanSaved int

	e.mu.Lock()
	cavemanSaved = e.telemetry.RecordCall(roleKey, model, usage, dur, cavemanLevel)
	if e.sess != nil {
		sessID = e.sess.ID
		if e.sess.Telemetry == nil {
			e.sess.Telemetry = &SessionTelemetry{}
		}
		e.sess.Telemetry.RecordCall(roleKey, model, usage, dur, cavemanLevel)
		_ = e.sess.Save()
	}
	repoPath := e.repo.Cwd
	e.mu.Unlock()

	recordGlobalCall(repoPath, sessID, roleKey, model, usage, dur, cavemanSaved)
}

func (e *Engine) recordRTKSavings(savedBytes int) {
	if savedBytes <= 0 {
		return
	}
	e.mu.Lock()
	e.savedBytes += savedBytes
	e.telemetry.RecordRTKSavings(savedBytes)
	if e.sess != nil {
		if e.sess.Telemetry == nil {
			e.sess.Telemetry = &SessionTelemetry{}
		}
		e.sess.Telemetry.RecordRTKSavings(savedBytes)
		_ = e.sess.Save()
	}
	e.mu.Unlock()

	recordGlobalRTKSavings(savedBytes)
}

// SessionTelemetrySnapshot returns a copy of the active session's telemetry
// (or engine-level telemetry if no loop session is active).
func (e *Engine) SessionTelemetrySnapshot() SessionTelemetry {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess != nil && e.sess.Telemetry != nil {
		return e.sess.Telemetry.Clone()
	}
	return e.telemetry.Clone()
}

// FormatStatsMarkdown renders a structured markdown report for `/stats` in TUI
// and human-readable CLI output.
func FormatStatsMarkdown(sess SessionTelemetry, global GlobalStats, sessionID string) string {
	return FormatStatsMarkdownWithReport(sess, global, sessionID, nil)
}

// FormatStatsMarkdownWithReport renders `/stats` markdown including token
// efficiency verdict, score, diagnosis, and actionable suggestions when calls
// have been recorded.
func FormatStatsMarkdownWithReport(sess SessionTelemetry, global GlobalStats, sessionID string, rep *EfficiencyReport) string {
	var b strings.Builder
	b.WriteString("### 📊 Token & Cost Telemetry\n\n")

	if sess.Total.Calls > 0 || sess.RTKSavedTokens > 0 {
		b.WriteString("#### Active Session")
		if sessionID != "" {
			b.WriteString(" (`")
			b.WriteString(sessionID)
			b.WriteString("`)")
		}
		b.WriteString("\n\n")
		writeUsageSummary(&b, sess.Total, sess.RTKSavedTokens, sess.CavemanEstSaved)
		if sess.Total.Calls > 0 {
			eff := rep
			if eff == nil {
				r := EvaluateTokenEfficiency(sess, global, EfficiencyOptions{Mode: ModeLoop})
				eff = &r
			}
			writeEfficiencySubsection(&b, *eff)
		}
		writeUsageTable(&b, "By Role", sess.ByRole, []string{"interviewer", "planner", "coder", "reviewer", "quick"})
		writeUsageTable(&b, "By Model", sess.ByModel, nil)
		b.WriteByte('\n')
	} else {
		b.WriteString("_No agent calls recorded in the active session yet._\n\n")
	}

	fmt.Fprintf(&b, "#### Global Lifetime Totals (`%s` · %d sessions)\n\n", StatsPath(), global.SessionsCount())
	if global.Total.Calls == 0 && global.RTKSavedTokens == 0 {
		b.WriteString("_No global telemetry recorded yet._\n")
		return b.String()
	}
	writeUsageSummary(&b, global.Total, global.RTKSavedTokens, global.CavemanEstSaved)
	writeUsageTable(&b, "Global By Role", global.ByRole, []string{"interviewer", "planner", "coder", "reviewer", "quick"})
	writeUsageTable(&b, "Global By Model", global.ByModel, nil)
	return strings.TrimSpace(b.String())
}

func writeEfficiencySubsection(b *strings.Builder, r EfficiencyReport) {
	fmt.Fprintf(b, "- **Efficiency:** %s (**%d/100**)", efficiencyBadge(r.Verdict), r.Score)
	if r.BaselineAvgTokens > 0 {
		sign := ""
		if r.DeltaVsBaselinePct > 0 {
			sign = "+"
		}
		fmt.Fprintf(b, " · vs avg: %s%.1f%% (%d tok)", sign, r.DeltaVsBaselinePct, r.BaselineAvgTokens)
	}
	b.WriteByte('\n')
	if len(r.Reasons) > 0 {
		fmt.Fprintf(b, "- **Diagnosis:** %s\n", strings.Join(r.Reasons, "; "))
	}
	if len(r.Suggestions) > 0 {
		fmt.Fprintf(b, "- **Suggestions:** %s\n", strings.Join(r.Suggestions, "; "))
	}
	b.WriteByte('\n')
}

func writeUsageSummary(b *strings.Builder, u UsageStats, rtkSaved, cavemanSaved int) {
	totalSaved := rtkSaved + cavemanSaved
	fmt.Fprintf(b, "- **Calls:** %d · **Duration:** %s\n", u.Calls, formatMillis(u.DurationMs))
	fmt.Fprintf(b, "- **Tokens:** %d total (in: %d · out: %d · thinking: %d)\n",
		u.TotalTokens, u.InputTokens, u.OutputTokens, u.ThinkingTokens)
	fmt.Fprintf(b, "- **Estimated Token Savings (RTK + Caveman):** ~%d tok (RTK: %d · Caveman: ~%d)\n\n",
		totalSaved, rtkSaved, cavemanSaved)
}

func writeUsageTable(b *strings.Builder, title string, m map[string]UsageStats, preferredOrder []string) {
	if len(m) == 0 {
		return
	}
	var keys []string
	seen := map[string]bool{}
	for _, k := range preferredOrder {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	keys = append(keys, rest...)

	fmt.Fprintf(b, "**%s**\n\n| Name | Calls | Input | Output | Thinking | Total | Duration |\n|---|---:|---:|---:|---:|---:|---:|\n", title)
	for _, k := range keys {
		u := m[k]
		fmt.Fprintf(b, "| `%s` | %d | %d | %d | %d | %d | %s |\n",
			k, u.Calls, u.InputTokens, u.OutputTokens, u.ThinkingTokens, u.TotalTokens, formatMillis(u.DurationMs))
	}
	b.WriteByte('\n')
}

func formatMillis(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return fmt.Sprintf("%dms", ms)
	}
	return d.Round(100 * time.Millisecond).String()
}

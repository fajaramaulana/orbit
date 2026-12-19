package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/fajaramaulana/orbit/internal/runner"
)

// PlanProgress summarizes checklist / numbered-step progress parsed from PLAN.md.
type PlanProgress struct {
	Done        int
	Total       int
	CurrentStep string
}

var (
	planCheckboxRe = regexp.MustCompile(`^\s*[-*]\s+\[([ xX])\]\s+(.+)$`)
	planStepRe     = regexp.MustCompile(`^\s*(\d+)\.\s+(.+)$`)
)

// ParsePlanProgress extracts checklist completion (`- [x]` vs `- [ ]`) or,
// when checkboxes are absent, numbered steps under `## Implementation Steps`
// (or any top-level numbered steps).
func ParsePlanProgress(planMD string, completedIter int) PlanProgress {
	var p PlanProgress
	for ln := range strings.SplitSeq(planMD, "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		if m := planCheckboxRe.FindStringSubmatch(ln); m != nil {
			p.Total++
			if strings.EqualFold(m[1], "x") {
				p.Done++
			} else if p.CurrentStep == "" {
				p.CurrentStep = oneLineStr(m[2], 60)
			}
		}
	}
	if p.Total > 0 {
		return p
	}

	// Fallback: numbered steps in PLAN.md (`## Implementation Steps` preferred).
	inSteps := false
	lowPlan := strings.ToLower(planMD)
	hasStepsSection := strings.Contains(lowPlan, "implementation steps") || strings.Contains(lowPlan, "langkah implementasi")
	var steps []string
	for ln := range strings.SplitSeq(planMD, "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "## ") {
			lowTrim := strings.ToLower(trim)
			inSteps = strings.Contains(lowTrim, "implementation steps") || strings.Contains(lowTrim, "langkah implementasi")
			continue
		}
		if hasStepsSection && !inSteps {
			continue
		}
		if m := planStepRe.FindStringSubmatch(ln); m != nil {
			steps = append(steps, oneLineStr(m[2], 60))
		}
	}
	p.Total = len(steps)
	if p.Total == 0 {
		return p
	}
	p.Done = min(max(0, completedIter), p.Total)
	if p.Done < p.Total {
		p.CurrentStep = steps[p.Done]
	} else {
		p.CurrentStep = steps[p.Total-1]
	}
	return p
}

// ContextStats summarizes active prompt/context usage for `/context` and the
// status bar context meter.
type ContextStats struct {
	Provider         string
	ActiveModel      string
	ActiveRole       string
	HeavyModel       string
	FastModel        string
	Caveman          string
	Effort           string
	TokenCompress    bool
	EconomyMode      bool
	MemoryBackend    string
	MemoryBytes      int
	SkillsEnabled    bool
	SkillsCount      int
	InstinctsEnabled bool
	InstinctsCount   int
	InstinctsBytes   int
	SavedTokens      int
	AutoCompactPct   int
	EstimatedTokens  int
	ContextWindow    int
	Percent          int
	LastInputTokens  int
	GoalBytes        int
	SpecBytes        int
	PlanBytes        int
	CompactBytes     int
	FeedbackBytes    int
	RulesBytes       int
	GlobalRulesBytes int
	PinnedBytes      int
	BashBytes        int
	ConventionFiles  []string
	GlobalRuleFiles  []string
	PinnedFiles      []string
}

// ContextStats calculates live context usage estimates for the active session.
func (e *Engine) ContextStats() ContextStats {
	cfg := e.Config()
	repo := e.Repo()
	s := e.session()
	snap := e.Snapshot()

	st := ContextStats{
		Provider:         snap.Provider,
		ActiveModel:      snap.Model,
		ActiveRole:       snap.ActiveRole,
		HeavyModel:       cfg.HeavyModel,
		FastModel:        cfg.FastModel,
		Caveman:          cfg.Caveman,
		Effort:           cfg.Effort,
		TokenCompress:    cfg.TokenCompress,
		EconomyMode:      cfg.EconomyMode,
		MemoryBackend:    cfg.Memory.Backend,
		SkillsEnabled:    cfg.Skills.IsEnabled(),
		SkillsCount:      len(e.Skills()),
		InstinctsEnabled: cfg.Instincts.Enabled,
		SavedTokens:      snap.SavedTokens,
		AutoCompactPct:   cfg.AutoCompactPct,
		ContextWindow:    cfg.ContextWindow,
		ConventionFiles:  RepoConventionFiles(repo),
		GlobalRuleFiles:  GlobalRuleFiles(),
		PinnedFiles:      e.PinnedFiles(),
	}
	if st.ContextWindow <= 0 {
		st.ContextWindow = 200000
	}

	var artifactBytes int
	if conv := LoadRepoConventions(repo); conv != "" {
		artifactBytes += len(conv)
	}
	if rules := LoadRepoRules(repo); rules != "" {
		st.RulesBytes = len(rules)
	}
	if gr := LoadGlobalRules(); gr != "" {
		st.GlobalRulesBytes = len(gr)
	}
	if pinned := e.pinnedFilesSection(); pinned != "" {
		st.PinnedBytes = len(pinned)
		artifactBytes += st.PinnedBytes
	}
	if cfg.Memory.IsLocal() {
		if mem, err := LoadRepoMemorySection(repo, cfg.Memory.EffectiveMaxBytes()); err == nil && mem != "" {
			st.MemoryBytes = len(mem)
			artifactBytes += st.MemoryBytes
		}
	}
	if proj, glob, err := e.ListInstincts(); err == nil {
		st.InstinctsCount = len(proj) + len(glob)
	}
	if cfg.Instincts.Enabled {
		task := ""
		if s != nil {
			task = s.Task
		}
		if inst := e.instinctsSection(task); inst != "" {
			st.InstinctsBytes = len(inst)
			artifactBytes += st.InstinctsBytes
		}
	}
	e.mu.Lock()
	for _, b := range e.bashCtxs {
		st.BashBytes += len(b.Command) + len(b.Output)
	}
	e.mu.Unlock()
	artifactBytes += st.BashBytes

	if s != nil {
		st.GoalBytes = len(s.ReadDoc("GOAL.md"))
		st.SpecBytes = len(s.ReadDoc("SPEC.md"))
		st.PlanBytes = len(s.ReadDoc("PLAN.md"))
		st.CompactBytes = len(s.ReadDoc("COMPACT.md"))
		st.FeedbackBytes = len(s.LastFeedback)
		st.LastInputTokens = s.LastInputTokens
		artifactBytes += st.GoalBytes + st.SpecBytes + st.PlanBytes + st.CompactBytes + st.FeedbackBytes
	}

	// ~4 chars per token heuristic for local artifacts when agy has not yet
	// reported input_tokens on this conversation, or max of both.
	estFromArtifacts := (artifactBytes + 3) / 4
	est := max(st.LastInputTokens, estFromArtifacts)
	st.EstimatedTokens = est
	st.Percent = min(100, (est*100)/st.ContextWindow)
	return st
}

// PinFile pins a repository file into persistent session context so every turn
// and subagent receives its contents automatically.
func (e *Engine) PinFile(pathArg string) (string, error) {
	pathArg = strings.TrimSpace(strings.TrimPrefix(pathArg, "@"))
	if pathArg == "" {
		return "", errors.New("usage: /pin <file-path>")
	}
	repo := e.Repo()
	abs := pathArg
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(repo.Cwd, pathArg)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("file not found: %s", pathArg)
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory, not a file", pathArg)
	}
	rel := pathArg
	if r, err := filepath.Rel(repo.Cwd, abs); err == nil && !strings.HasPrefix(r, "..") {
		rel = filepath.ToSlash(r)
	}
	e.mu.Lock()
	if !slices.Contains(e.pinnedFiles, rel) {
		e.pinnedFiles = append(e.pinnedFiles, rel)
	}
	if e.sess != nil {
		e.sess.PinnedFiles = slices.Clone(e.pinnedFiles)
		_ = e.sess.Save()
	}
	e.mu.Unlock()
	e.emitStatus()
	return rel, nil
}

// UnpinFile removes one pinned file (or all pinned files when pathArg == "" or "all").
func (e *Engine) UnpinFile(pathArg string) int {
	pathArg = strings.TrimSpace(strings.TrimPrefix(pathArg, "@"))
	e.mu.Lock()
	defer func() {
		if e.sess != nil {
			e.sess.PinnedFiles = slices.Clone(e.pinnedFiles)
			_ = e.sess.Save()
		}
		e.mu.Unlock()
		e.emitStatus()
	}()
	if pathArg == "" || strings.EqualFold(pathArg, "all") {
		n := len(e.pinnedFiles)
		e.pinnedFiles = nil
		return n
	}
	before := len(e.pinnedFiles)
	e.pinnedFiles = slices.DeleteFunc(e.pinnedFiles, func(p string) bool {
		return p == pathArg || filepath.ToSlash(p) == filepath.ToSlash(pathArg)
	})
	return before - len(e.pinnedFiles)
}

// PinnedFiles returns the list of currently pinned file paths.
func (e *Engine) PinnedFiles() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.pinnedFiles)
}

func (e *Engine) pinnedFilesSection() string {
	paths := e.PinnedFiles()
	if len(paths) == 0 {
		return ""
	}
	repo := e.Repo()
	var b strings.Builder
	b.WriteString("# PINNED FILES (/pin — always included in context)\n")
	total := 0
	const maxTotal = 48 * 1024
	for _, rel := range paths {
		if total >= maxTotal {
			break
		}
		abs := rel
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(repo.Cwd, rel)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		chunk := runner.TruncateMiddle(string(data), 16*1024)
		total += len(chunk)
		fmt.Fprintf(&b, "## %s\n```\n%s\n```\n\n", rel, strings.TrimRight(chunk, "\n"))
	}
	if total == 0 {
		return ""
	}
	return strings.TrimSpace(b.String())
}

package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

const (
	InstinctScopeProject   = "project"
	InstinctScopeGlobal    = "global"
	InstinctDistillTimeout = 60 * time.Second
)

// Instinct represents a confidence-scored atomic engineering pattern learned
// from sessions or added manually via /instincts add.
type Instinct struct {
	ID         string    `json:"id"`
	Trigger    string    `json:"trigger"`
	Action     string    `json:"action"`
	Domain     string    `json:"domain,omitempty"`
	Scope      string    `json:"scope"` // project | global
	Confidence float64   `json:"confidence"`
	Evidence   []string  `json:"evidence,omitempty"`
	Hits       int       `json:"hits"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	PromotedTo string    `json:"promoted_to,omitempty"`
}

// InstinctCandidate is the JSON schema emitted by the distillation prompt.
type InstinctCandidate struct {
	Trigger    string  `json:"trigger"`
	Action     string  `json:"action"`
	Domain     string  `json:"domain,omitempty"`
	Scope      string  `json:"scope,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	Evidence   string  `json:"evidence,omitempty"`
}

// ProjectInstinctsPath returns ~/.local/share/orbit/instincts/projects/<repo-hash>.json.
func ProjectInstinctsPath(r RepoInfo) string {
	return filepath.Join(InstinctsDir(), "projects", repoMemoryKey(r)+".json")
}

// GlobalInstinctsPath returns ~/.local/share/orbit/instincts/global.json.
func GlobalInstinctsPath() string {
	return filepath.Join(InstinctsDir(), "global.json")
}

// LoadInstinctsFile reads an instinct JSON store. Missing file returns (nil, nil).
func LoadInstinctsFile(path string) ([]Instinct, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, nil
	}
	var items []Instinct
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return nil, err
	}
	return items, nil
}

// SaveInstinctsFile redacts secrets and atomically writes items to path.
func SaveInstinctsFile(path string, items []Instinct) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	clean := make([]Instinct, 0, len(items))
	for _, it := range items {
		it.Trigger, _ = RedactSecrets(strings.TrimSpace(it.Trigger))
		it.Action, _ = RedactSecrets(strings.TrimSpace(it.Action))
		if it.Trigger == "" || it.Action == "" {
			continue
		}
		it.Scope = normalizeInstinctScope(it.Scope)
		it.Confidence = clampInstinctConfidence(it.Confidence)
		if len(it.Evidence) > 0 {
			evs := make([]string, 0, len(it.Evidence))
			for _, ev := range it.Evidence {
				ev, _ = RedactSecrets(strings.TrimSpace(ev))
				if ev != "" {
					evs = append(evs, ev)
				}
			}
			it.Evidence = evs
		}
		clean = append(clean, it)
	}
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'))
}

func normalizeInstinctScope(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), InstinctScopeGlobal) {
		return InstinctScopeGlobal
	}
	return InstinctScopeProject
}

func instinctKey(scope, trigger, action string) string {
	norm := func(v string) string {
		return strings.ToLower(strings.Join(strings.Fields(v), " "))
	}
	raw := normalizeInstinctScope(scope) + "|" + norm(trigger) + "|" + norm(action)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:6])
}

// UpsertInstinct inserts a new instinct or reinforces an existing matching instinct.
func UpsertInstinct(items []Instinct, cand InstinctCandidate, now time.Time) ([]Instinct, Instinct) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	trig, _ := RedactSecrets(strings.TrimSpace(cand.Trigger))
	act, _ := RedactSecrets(strings.TrimSpace(cand.Action))
	ev, _ := RedactSecrets(strings.TrimSpace(cand.Evidence))
	scope := normalizeInstinctScope(cand.Scope)
	dom := strings.ToLower(strings.TrimSpace(cand.Domain))
	id := instinctKey(scope, trig, act)

	for i := range items {
		if items[i].ID == id || (strings.EqualFold(items[i].Trigger, trig) && strings.EqualFold(items[i].Action, act) && normalizeInstinctScope(items[i].Scope) == scope) {
			items[i].Hits++
			next := items[i].Confidence + 0.1
			if cand.Confidence > next {
				next = cand.Confidence
			}
			items[i].Confidence = clampInstinctConfidence(next)
			if items[i].Domain == "" && dom != "" {
				items[i].Domain = dom
			}
			if ev != "" && !containsString(items[i].Evidence, ev) {
				items[i].Evidence = append(items[i].Evidence, ev)
				if len(items[i].Evidence) > 5 {
					items[i].Evidence = items[i].Evidence[len(items[i].Evidence)-5:]
				}
			}
			items[i].UpdatedAt = now
			return items, items[i]
		}
	}

	conf := cand.Confidence
	if conf <= 0 {
		conf = 0.55
	}
	conf = clampInstinctConfidence(conf)
	inst := Instinct{
		ID:         id,
		Trigger:    trig,
		Action:     act,
		Domain:     dom,
		Scope:      scope,
		Confidence: conf,
		Hits:       1,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if ev != "" {
		inst.Evidence = []string{ev}
	}
	items = append(items, inst)
	return items, inst
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

// ParseInstinctCandidates parses a JSON array of InstinctCandidate from model output,
// tolerating surrounding markdown code fences or prose.
func ParseInstinctCandidates(raw string) ([]InstinctCandidate, error) {
	txt := strings.TrimSpace(raw)
	if txt == "" {
		return nil, errors.New("empty instinct response")
	}
	if start := strings.IndexByte(txt, '['); start >= 0 {
		if end := strings.LastIndexByte(txt, ']'); end > start {
			txt = txt[start : end+1]
		}
	}
	var cands []InstinctCandidate
	if err := json.Unmarshal([]byte(txt), &cands); err != nil {
		return nil, err
	}
	out := make([]InstinctCandidate, 0, len(cands))
	for _, c := range cands {
		c.Trigger = strings.TrimSpace(c.Trigger)
		c.Action = strings.TrimSpace(c.Action)
		if c.Trigger == "" || c.Action == "" {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// SelectInstinctsForTask filters instincts by minConf and ranks them by task relevance and confidence.
func SelectInstinctsForTask(items []Instinct, task string, minConf float64) []Instinct {
	if len(items) == 0 {
		return nil
	}
	lowTask := strings.ToLower(strings.TrimSpace(task))
	type ranked struct {
		inst  Instinct
		score int
	}
	var out []ranked
	for _, it := range items {
		if it.Confidence < minConf || strings.TrimSpace(it.Trigger) == "" || strings.TrimSpace(it.Action) == "" {
			continue
		}
		sc := 0
		if lowTask != "" {
			if it.Domain != "" && strings.Contains(lowTask, strings.ToLower(it.Domain)) {
				sc += 3
			}
			for _, field := range []string{it.Trigger, it.Action} {
				for tok := range strings.FieldsFuncSeq(strings.ToLower(field), func(r rune) bool {
					return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' && r != '_'
				}) {
					if len(tok) >= 4 && !isSkillStopWord(tok) && strings.Contains(lowTask, tok) {
						sc++
					}
				}
			}
		}
		out = append(out, ranked{inst: it, score: sc})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		if out[i].inst.Confidence != out[j].inst.Confidence {
			return out[i].inst.Confidence > out[j].inst.Confidence
		}
		if out[i].inst.Hits != out[j].inst.Hits {
			return out[i].inst.Hits > out[j].inst.Hits
		}
		return out[i].inst.ID < out[j].inst.ID
	})
	res := make([]Instinct, len(out))
	for i, r := range out {
		res[i] = r.inst
	}
	return res
}

// FormatInstinctsPrompt formats selected instincts into a secret-redacted, byte-capped prompt section.
func FormatInstinctsPrompt(items []Instinct, maxBytes int) string {
	if len(items) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = DefaultInstinctsMaxBytes
	}
	const header = "# LEARNED INSTINCTS (confidence-scored)\n"
	if len(header) >= maxBytes {
		return ""
	}
	var b strings.Builder
	b.WriteString(header)
	for _, it := range items {
		trig, _ := RedactSecrets(strings.TrimSpace(it.Trigger))
		act, _ := RedactSecrets(strings.TrimSpace(it.Action))
		if trig == "" || act == "" {
			continue
		}
		line := fmt.Sprintf("- [%.2f|%s] **When:** %s **Do:** %s\n", it.Confidence, normalizeInstinctScope(it.Scope), trig, act)
		if b.Len()+len(line) > maxBytes {
			break
		}
		b.WriteString(line)
	}
	if b.Len() == len(header) {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}

// EvolveInstinctsToRules promotes unpromoted project and global instincts with
// confidence >= minConf into RepoRulesPath / GlobalEvolvedRulesPath.
func EvolveInstinctsToRules(repo RepoInfo, minConf float64) (int, error) {
	projPath := ProjectInstinctsPath(repo)
	globPath := GlobalInstinctsPath()

	proj, err := LoadInstinctsFile(projPath)
	if err != nil {
		return 0, err
	}
	glob, err := LoadInstinctsFile(globPath)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC()
	promoted := 0
	projChanged := false
	globChanged := false

	promoteSlice := func(items []Instinct, isGlobal bool) (bool, error) {
		changed := false
		for i := range items {
			if items[i].PromotedTo != "" || items[i].Confidence < minConf {
				continue
			}
			rule, _ := RedactSecrets(fmt.Sprintf("When %s: %s", strings.TrimSpace(items[i].Trigger), strings.TrimSpace(items[i].Action)))
			if isGlobal {
				if _, err := AddGlobalRuleDedup(rule); err != nil {
					return changed, err
				}
			} else {
				if _, err := AddRepoRuleDedup(repo, rule); err != nil {
					return changed, err
				}
			}
			items[i].PromotedTo = "rules"
			items[i].UpdatedAt = now
			changed = true
			promoted++
		}
		return changed, nil
	}

	if projChanged, err = promoteSlice(proj, false); err != nil {
		return promoted, err
	}
	if globChanged, err = promoteSlice(glob, true); err != nil {
		return promoted, err
	}
	if projChanged {
		if err := SaveInstinctsFile(projPath, proj); err != nil {
			return promoted, err
		}
	}
	if globChanged {
		if err := SaveInstinctsFile(globPath, glob); err != nil {
			return promoted, err
		}
	}
	return promoted, nil
}

// EvolveInstinctsToSkill promotes unpromoted instincts with confidence >= minConf
// into an ECC SKILL.md pack under ~/.config/orbit/skills/<skillName>/SKILL.md.
func EvolveInstinctsToSkill(repo RepoInfo, skillName string, minConf float64) (string, int, error) {
	slug := sanitizeSkillSlug(skillName)
	if slug == "" {
		return "", 0, errors.New("invalid skill name")
	}
	projPath := ProjectInstinctsPath(repo)
	globPath := GlobalInstinctsPath()

	proj, err := LoadInstinctsFile(projPath)
	if err != nil {
		return "", 0, err
	}
	glob, err := LoadInstinctsFile(globPath)
	if err != nil {
		return "", 0, err
	}

	var eligible []Instinct
	for _, it := range proj {
		if it.PromotedTo == "" && it.Confidence >= minConf {
			eligible = append(eligible, it)
		}
	}
	for _, it := range glob {
		if it.PromotedTo == "" && it.Confidence >= minConf {
			eligible = append(eligible, it)
		}
	}
	if len(eligible) == 0 {
		return "", 0, fmt.Errorf("no unpromoted instincts with confidence >= %.2f", minConf)
	}

	skillPath := filepath.Join(SkillsDir(), slug, "SKILL.md")
	var existingBody string
	desc := "Evolved instincts pack for " + oneLineStr(repo.Name, 120)
	seenTag := map[string]bool{}
	var tags []string
	addTag := func(raw string) {
		if t := sanitizeSkillSlug(raw); t != "" && !seenTag[t] {
			seenTag[t] = true
			tags = append(tags, t)
		}
	}

	if st, statErr := os.Stat(skillPath); statErr == nil {
		if st.IsDir() {
			return "", 0, fmt.Errorf("skill path %s is a directory", skillPath)
		}
		raw, readErr := os.ReadFile(skillPath)
		if readErr != nil {
			return "", 0, fmt.Errorf("read existing skill %q: %w", slug, readErr)
		}
		existing := parseSkillMarkdown(slug, skillPath, string(raw))
		if !strings.EqualFold(strings.TrimSpace(existing.Origin), "orbit-evolve") {
			return "", 0, fmt.Errorf("skill %q already exists and is not managed by orbit-evolve (origin: %q)", slug, existing.Origin)
		}
		if strings.TrimSpace(existing.Description) != "" {
			desc = oneLineStr(existing.Description, 160)
		}
		for _, t := range existing.Tags {
			addTag(t)
		}
		existingBody = strings.TrimSpace(existing.Body)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", 0, statErr
	}

	for _, it := range eligible {
		addTag(it.Domain)
	}
	sort.Strings(tags)

	var body strings.Builder
	if existingBody != "" {
		body.WriteString(existingBody)
		body.WriteByte('\n')
	} else {
		fmt.Fprintf(&body, "# %s\n\n", slug)
	}
	for _, it := range eligible {
		trig, _ := RedactSecrets(strings.TrimSpace(it.Trigger))
		act, _ := RedactSecrets(strings.TrimSpace(it.Action))
		prefix := fmt.Sprintf("- **When:** %s — **Do:** %s", trig, act)
		bullet := fmt.Sprintf("%s _(confidence: %.2f, scope: %s)_", prefix, it.Confidence, normalizeInstinctScope(it.Scope))
		if existingBody != "" && (hasExactRuleLine(existingBody, bullet) || strings.Contains(existingBody, prefix)) {
			continue
		}
		body.WriteString(bullet)
		body.WriteByte('\n')
	}

	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", slug)
	fmt.Fprintf(&b, "description: %s\n", strconv.Quote(desc))
	b.WriteString("origin: orbit-evolve\n")
	if len(tags) > 0 {
		fmt.Fprintf(&b, "tags: [%s]\n", strings.Join(tags, ", "))
	}
	b.WriteString("---\n\n")
	b.WriteString(body.String())

	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		return "", 0, err
	}
	if err := writeFileAtomic(skillPath, []byte(b.String())); err != nil {
		return "", 0, err
	}

	now := time.Now().UTC()
	markPromoted := func(items []Instinct) bool {
		changed := false
		for i := range items {
			if items[i].PromotedTo == "" && items[i].Confidence >= minConf {
				items[i].PromotedTo = "skill:" + slug
				items[i].UpdatedAt = now
				changed = true
			}
		}
		return changed
	}
	if markPromoted(proj) {
		if err := SaveInstinctsFile(projPath, proj); err != nil {
			return skillPath, len(eligible), err
		}
	}
	if markPromoted(glob) {
		if err := SaveInstinctsFile(globPath, glob); err != nil {
			return skillPath, len(eligible), err
		}
	}
	return skillPath, len(eligible), nil
}

func sanitizeSkillSlug(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastDash := false
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// SetInstinctsEnabled enables or disables continuous-learning instincts and persists config.
func (e *Engine) SetInstinctsEnabled(enabled bool) error {
	e.mu.Lock()
	e.cfg.Instincts.Enabled = enabled
	e.cfg.normalize()
	cfg := e.cfg
	e.mu.Unlock()
	err := SaveConfig(cfg)
	e.emitStatus()
	return err
}

// ListInstincts returns project and global instincts for the current repository.
func (e *Engine) ListInstincts() ([]Instinct, []Instinct, error) {
	repo := e.Repo()
	proj, err := LoadInstinctsFile(ProjectInstinctsPath(repo))
	if err != nil {
		return nil, nil, err
	}
	glob, err := LoadInstinctsFile(GlobalInstinctsPath())
	if err != nil {
		return proj, nil, err
	}
	return proj, glob, nil
}

// AddManualInstinct inserts or reinforces a manual instinct in the specified scope.
func (e *Engine) AddManualInstinct(scope, trigger, action string, conf float64) (Instinct, error) {
	trigger = strings.TrimSpace(trigger)
	action = strings.TrimSpace(action)
	if trigger == "" || action == "" {
		return Instinct{}, errors.New("both trigger and action are required")
	}
	scope = normalizeInstinctScope(scope)
	path := ProjectInstinctsPath(e.Repo())
	if scope == InstinctScopeGlobal {
		path = GlobalInstinctsPath()
	}
	items, err := LoadInstinctsFile(path)
	if err != nil {
		return Instinct{}, err
	}
	if conf <= 0 {
		conf = 0.7
	}
	updated, inst := UpsertInstinct(items, InstinctCandidate{
		Trigger:    trigger,
		Action:     action,
		Scope:      scope,
		Confidence: conf,
		Evidence:   "manual",
	}, time.Now().UTC())
	if err := SaveInstinctsFile(path, updated); err != nil {
		return Instinct{}, err
	}
	e.emitStatus()
	return inst, nil
}

// ClearInstincts removes stored instincts for "project", "global", or "all".
func (e *Engine) ClearInstincts(scope string) error {
	repo := e.Repo()
	rm := func(p string) error {
		err := os.Remove(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", "all":
		if err := rm(ProjectInstinctsPath(repo)); err != nil {
			return err
		}
		if err := rm(GlobalInstinctsPath()); err != nil {
			return err
		}
	case InstinctScopeProject:
		if err := rm(ProjectInstinctsPath(repo)); err != nil {
			return err
		}
	case InstinctScopeGlobal:
		if err := rm(GlobalInstinctsPath()); err != nil {
			return err
		}
	default:
		return fmt.Errorf("invalid scope %q (expected project, global, or all)", scope)
	}
	e.emitStatus()
	return nil
}

// EvolveToRules promotes high-confidence instincts into persistent rules.
func (e *Engine) EvolveToRules() (int, error) {
	cfg := e.Config()
	n, err := EvolveInstinctsToRules(e.Repo(), cfg.Instincts.EffectiveEvolveConfidence())
	if err == nil {
		e.emitStatus()
	}
	return n, err
}

// EvolveToSkill promotes high-confidence instincts into an ECC SKILL.md pack and reloads skills.
func (e *Engine) EvolveToSkill(name string) (string, int, error) {
	cfg := e.Config()
	p, n, err := EvolveInstinctsToSkill(e.Repo(), name, cfg.Instincts.EffectiveEvolveConfidence())
	if err != nil {
		return "", 0, err
	}
	_, _ = e.ReloadSkills()
	return p, n, nil
}

func (e *Engine) instinctsSection(task string) string {
	cfg := e.Config()
	if !cfg.Instincts.Enabled {
		return ""
	}
	proj, glob, err := e.ListInstincts()
	if err != nil {
		e.warnOnce("instincts_read", "⚠ Instincts skipped (%v) — continuing without instinct injection.", err)
		return ""
	}
	all := make([]Instinct, 0, len(proj)+len(glob))
	all = append(all, proj...)
	all = append(all, glob...)
	selected := SelectInstinctsForTask(all, task, cfg.Instincts.EffectiveMinConfidence())
	return FormatInstinctsPrompt(selected, cfg.Instincts.EffectiveMaxBytes())
}

func (e *Engine) instinctDistillTimeout() time.Duration {
	e.mu.Lock()
	d := e.instinctTimeout
	e.mu.Unlock()
	if d > 0 {
		return d
	}
	return InstinctDistillTimeout
}

func (e *Engine) distillSessionInstincts(ctx context.Context, s *Session) {
	cfg := e.Config()
	if !cfg.Instincts.Enabled || s == nil {
		return
	}
	repo := e.Repo()
	digest := BuildSessionRolloutDigest(s, repo.Cwd)
	if strings.TrimSpace(digest) == "" {
		return
	}

	projPath := ProjectInstinctsPath(repo)
	globPath := GlobalInstinctsPath()
	proj, err := LoadInstinctsFile(projPath)
	if err != nil {
		e.info(LWarn, "⚠ Existing project instincts unreadable (%v) — starting fresh.", err)
		proj = nil
	}
	glob, err := LoadInstinctsFile(globPath)
	if err != nil {
		e.info(LWarn, "⚠ Existing global instincts unreadable (%v) — starting fresh.", err)
		glob = nil
	}

	existing := make([]Instinct, 0, len(proj)+len(glob))
	existing = append(existing, proj...)
	existing = append(existing, glob...)
	var existingJSON string
	if len(existing) > 0 {
		if b, merr := json.Marshal(existing); merr == nil {
			existingJSON = runner.TruncateMiddle(string(b), 2048)
		}
	}

	prompt := prompts.BuildInstinctDistillPrompt(repo.Name, e.VerifyPlan().StackLabel(), existingJSON, digest)
	timeout := e.instinctDistillTimeout()
	if ctx == nil {
		ctx = context.Background()
	}
	ictx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	eff := "low"
	if ModelHasEffortSuffix(cfg.FastModel) {
		eff = ""
	}
	e.mu.Lock()
	runFn := e.runFunc
	provBin := e.providerBin
	provName := ""
	var caps runner.Capabilities
	if e.provider != nil {
		provName = e.provider.Name()
		caps = e.provider.Capabilities()
	}
	e.mu.Unlock()
	if runFn == nil {
		return
	}
	if !caps.Effort {
		eff = ""
	}
	roMode := cfg.ReadOnlyMode
	if !caps.Mode {
		roMode = ""
	}
	pt := timeout
	if !caps.PrintTimeout {
		pt = 0
	}

	res, err := runFn(ictx, runner.Options{
		Provider:        provName,
		Binary:          provBin,
		Dir:             repo.Cwd,
		Prompt:          prompt,
		Model:           cfg.FastModel,
		Effort:          eff,
		Mode:            roMode,
		PrintTimeout:    pt,
		SkipPermissions: cfg.SkipPermissions,
	}, nil)
	if err != nil {
		e.info(LWarn, "⚠ Instinct distillation failed (%v) — keeping existing instincts.", err)
		return
	}
	if !res.OK() || strings.TrimSpace(res.Response) == "" {
		e.info(LWarn, "⚠ Instinct distillation returned empty/failed result — keeping existing instincts.")
		return
	}

	cands, err := ParseInstinctCandidates(res.Response)
	if err != nil {
		e.info(LWarn, "⚠ Instinct distillation returned invalid JSON (%v) — keeping existing instincts.", err)
		return
	}
	if len(cands) == 0 {
		return
	}

	// Reload latest instinct stores immediately before upserting so concurrent
	// /instincts add, /instincts clear, or /evolve updates during the LLM call
	// are never clobbered.
	freshProj, err := LoadInstinctsFile(projPath)
	if err != nil {
		e.info(LWarn, "⚠ Reloading project instincts failed (%v) — skipping project update.", err)
	}
	freshGlob, globErr := LoadInstinctsFile(globPath)
	if globErr != nil {
		e.info(LWarn, "⚠ Reloading global instincts failed (%v) — skipping global update.", globErr)
	}

	now := time.Now().UTC()
	projDirty, globDirty := false, false
	for _, c := range cands {
		if normalizeInstinctScope(c.Scope) == InstinctScopeGlobal {
			if globErr == nil {
				freshGlob, _ = UpsertInstinct(freshGlob, c, now)
				globDirty = true
			}
		} else {
			if err == nil {
				freshProj, _ = UpsertInstinct(freshProj, c, now)
				projDirty = true
			}
		}
	}
	if projDirty {
		if err := SaveInstinctsFile(projPath, freshProj); err != nil {
			e.info(LWarn, "⚠ Project instincts save failed (%v).", err)
		}
	}
	if globDirty {
		if err := SaveInstinctsFile(globPath, freshGlob); err != nil {
			e.info(LWarn, "⚠ Global instincts save failed (%v).", err)
		}
	}
	e.mu.Lock()
	delete(e.warned, "instincts_read")
	e.mu.Unlock()
}

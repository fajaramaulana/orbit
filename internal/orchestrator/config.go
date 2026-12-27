package orchestrator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/runner"

	"github.com/BurntSushi/toml"
)

// ErrNotGitRepo is returned by git-only operations such as Rewind when run
// outside a git working tree.
var ErrNotGitRepo = errors.New("this directory is not a git repository")

// HooksConfig configures lifecycle shell hooks in config.toml ([hooks] or [repos."...".hooks]).
type HooksConfig struct {
	PreVerify string `toml:"pre_verify,omitempty" json:"pre_verify,omitempty"`
	PostCode  string `toml:"post_code,omitempty" json:"post_code,omitempty"`
	OnDone    string `toml:"on_done,omitempty" json:"on_done,omitempty"`
	OnFail    string `toml:"on_fail,omitempty" json:"on_fail,omitempty"`
}

// RepoConfig holds per-repository overrides stored in global config.toml
// so the target repository stays 100% clutter-free.
type RepoConfig struct {
	VerifyCmd              string      `toml:"verify_cmd" json:"verify_cmd,omitempty"`
	ProtectedPaths         []string    `toml:"protected_paths,omitempty" json:"protected_paths,omitempty"`
	BlockedCommands        []string    `toml:"blocked_commands,omitempty" json:"blocked_commands,omitempty"`
	ExcludeProtectedPaths  []string    `toml:"exclude_protected_paths,omitempty" json:"exclude_protected_paths,omitempty"`
	ExcludeBlockedCommands []string    `toml:"exclude_blocked_commands,omitempty" json:"exclude_blocked_commands,omitempty"`
	Hooks                  HooksConfig `toml:"hooks,omitempty" json:"hooks,omitempty"`
}

// TelegramConfig configures the optional Telegram Bot API bridge ([telegram] in config.toml).
type TelegramConfig struct {
	Enabled        bool    `toml:"enabled" json:"enabled"`
	Token          string  `toml:"token,omitempty" json:"token,omitempty"`
	AllowedChatIDs []int64 `toml:"allowed_chat_ids,omitempty" json:"allowed_chat_ids,omitempty"`
	PollTimeoutSec int     `toml:"poll_timeout_sec,omitempty" json:"poll_timeout_sec,omitempty"`
}

// IsActive reports whether the Telegram bridge is enabled with a non-empty bot token.
func (t TelegramConfig) IsActive() bool {
	return t.Enabled && strings.TrimSpace(t.Token) != ""
}

// PRWorkflowConfig configures the post-verification Git + PR/MR workflow ([pr_workflow] in config.toml).
type PRWorkflowConfig struct {
	Enabled           *bool  `toml:"enabled,omitempty" json:"enabled,omitempty"`
	BaseBranch        string `toml:"base_branch,omitempty" json:"base_branch,omitempty"`
	MaxReviewRounds   int    `toml:"max_review_rounds,omitempty" json:"max_review_rounds,omitempty"`
	CIPollTimeoutSec  int    `toml:"ci_poll_timeout_sec,omitempty" json:"ci_poll_timeout_sec,omitempty"`
	CIPollIntervalSec int    `toml:"ci_poll_interval_sec,omitempty" json:"ci_poll_interval_sec,omitempty"`
}

// IsEnabled reports whether the post-verification PR/MR workflow is enabled (defaults to true).
func (p PRWorkflowConfig) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

const (
	DefaultSkillsMaxSkills = 3
	MaxSkillsLimit         = 10
	DefaultSkillsMaxBytes  = 8192
	MinSkillsMaxBytes      = 512

	DefaultInstinctsMaxBytes         = 2048
	MinInstinctsMaxBytes             = 256
	DefaultInstinctsMinConfidence    = 0.6
	DefaultInstinctsEvolveConfidence = 0.8
)

// SkillsConfig configures on-demand ECC SKILL.md loading ([skills] in config.toml).
type SkillsConfig struct {
	Enabled   *bool `toml:"enabled,omitempty" json:"enabled,omitempty"`
	MaxSkills int   `toml:"max_skills,omitempty" json:"max_skills,omitempty"`
	MaxBytes  int   `toml:"max_bytes,omitempty" json:"max_bytes,omitempty"`
}

// IsEnabled reports whether on-demand skill loading is enabled (defaults to true).
func (s SkillsConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// EffectiveMaxSkills returns the maximum number of matched skills per prompt, clamped to [1, 10].
func (s SkillsConfig) EffectiveMaxSkills() int {
	if s.MaxSkills <= 0 {
		return DefaultSkillsMaxSkills
	}
	if s.MaxSkills > MaxSkillsLimit {
		return MaxSkillsLimit
	}
	return s.MaxSkills
}

// EffectiveMaxBytes returns the byte budget for injected skills, at least MinSkillsMaxBytes.
func (s SkillsConfig) EffectiveMaxBytes() int {
	if s.MaxBytes <= 0 {
		return DefaultSkillsMaxBytes
	}
	if s.MaxBytes < MinSkillsMaxBytes {
		return MinSkillsMaxBytes
	}
	return s.MaxBytes
}

// InstinctsConfig configures opt-in continuous-learning instincts ([instincts] in config.toml).
type InstinctsConfig struct {
	Enabled          bool    `toml:"enabled,omitempty" json:"enabled,omitempty"`
	MaxBytes         int     `toml:"max_bytes,omitempty" json:"max_bytes,omitempty"`
	MinConfidence    float64 `toml:"min_confidence,omitempty" json:"min_confidence,omitempty"`
	EvolveConfidence float64 `toml:"evolve_confidence,omitempty" json:"evolve_confidence,omitempty"`
}

// EffectiveMaxBytes returns the byte budget for injected instincts, at least MinInstinctsMaxBytes.
func (ic InstinctsConfig) EffectiveMaxBytes() int {
	if ic.MaxBytes <= 0 {
		return DefaultInstinctsMaxBytes
	}
	if ic.MaxBytes < MinInstinctsMaxBytes {
		return MinInstinctsMaxBytes
	}
	return ic.MaxBytes
}

// EffectiveMinConfidence returns the minimum confidence threshold for prompt injection, clamped to [0.3, 0.9].
func (ic InstinctsConfig) EffectiveMinConfidence() float64 {
	if ic.MinConfidence <= 0 {
		return DefaultInstinctsMinConfidence
	}
	return clampInstinctConfidence(ic.MinConfidence)
}

// EffectiveEvolveConfidence returns the minimum confidence threshold for /evolve promotion, clamped to [0.3, 0.9].
func (ic InstinctsConfig) EffectiveEvolveConfidence() float64 {
	if ic.EvolveConfidence <= 0 {
		return DefaultInstinctsEvolveConfidence
	}
	return clampInstinctConfidence(ic.EvolveConfidence)
}

func clampInstinctConfidence(v float64) float64 {
	if v < 0.3 {
		return 0.3
	}
	if v > 0.9 {
		return 0.9
	}
	return v
}

// MemoryConfig configures opt-in local session memory ([memory] in config.toml).
type MemoryConfig struct {
	Backend  string `toml:"backend,omitempty" json:"backend,omitempty"`
	MaxBytes int    `toml:"max_bytes,omitempty" json:"max_bytes,omitempty"`
}

// IsLocal reports whether the local session memory backend is enabled.
func (m MemoryConfig) IsLocal() bool {
	b, ok := NormalizeMemoryBackend(m.Backend)
	return ok && b == MemoryBackendLocal
}

// EffectiveMaxBytes returns the configured byte cap for memory_summary.md.
func (m MemoryConfig) EffectiveMaxBytes() int {
	if m.MaxBytes <= 0 {
		return DefaultMemoryMaxBytes
	}
	if m.MaxBytes < MinMemoryMaxBytes {
		return MinMemoryMaxBytes
	}
	return m.MaxBytes
}

// Config is user-level configuration stored in ~/.config/orbit/config.toml
// (never inside the target repository).
type Config struct {
	Provider           string                `toml:"provider,omitempty" json:"provider,omitempty"`
	ProviderBin        string                `toml:"provider_bin,omitempty" json:"provider_bin,omitempty"`
	AgyBin             string                `toml:"agy_bin,omitempty" json:"agy_bin,omitempty"`
	HeavyModel         string                `toml:"heavy_model" json:"heavy_model"`
	FastModel          string                `toml:"fast_model" json:"fast_model"`
	PlannerModel       string                `toml:"planner_model,omitempty" json:"planner_model,omitempty"`
	CoderModel         string                `toml:"coder_model,omitempty" json:"coder_model,omitempty"`
	HeavyChain         []string              `toml:"heavy_chain,omitempty" json:"heavy_chain,omitempty"`
	FastChain          []string              `toml:"fast_chain,omitempty" json:"fast_chain,omitempty"`
	heavyExplicit      bool                  `toml:"-" json:"-"`
	fastExplicit       bool                  `toml:"-" json:"-"`
	heavyCLI           bool                  `toml:"-" json:"-"`
	fastCLI            bool                  `toml:"-" json:"-"`
	providerOverridden bool                  `toml:"-" json:"-"`
	MaxIter            int                   `toml:"max_iter" json:"max_iter"`
	MaxSessionTokens   int                   `toml:"max_session_tokens" json:"max_session_tokens"`
	IterDelaySec       int                   `toml:"iter_delay_sec" json:"iter_delay_sec"`
	PrintTimeout       string                `toml:"print_timeout" json:"print_timeout"`
	CoderMode          string                `toml:"coder_mode" json:"coder_mode"`
	ReadOnlyMode       string                `toml:"readonly_mode" json:"readonly_mode"`
	ResetEvery         int                   `toml:"reset_every" json:"reset_every"`
	SkipPermissions    bool                  `toml:"skip_permissions" json:"skip_permissions"`
	Notifications      bool                  `toml:"notifications" json:"notifications"`
	ContextWindow      int                   `toml:"context_window" json:"context_window"`
	AutoCompactPct     int                   `toml:"auto_compact_pct" json:"auto_compact_pct"`   // auto-compact threshold (default 75)
	Caveman            string                `toml:"caveman,omitempty" json:"caveman,omitempty"` // off | lite | full | ultra
	TokenCompress      bool                  `toml:"token_compress" json:"token_compress"`       // RTK-style CLI output compression
	Effort             string                `toml:"effort,omitempty" json:"effort,omitempty"`   // "" | low | medium | high | xhigh | max
	EconomyMode        bool                  `toml:"economy_mode" json:"economy_mode"`           // prefer fast model for interview/spec/ask/iter-1
	MouseCapture       bool                  `toml:"mouse_capture" json:"mouse_capture"`         // enable TUI mouse drag-select & wheel scroll
	ProtectedPaths     []string              `toml:"protected_paths,omitempty" json:"protected_paths,omitempty"`
	BlockedCommands    []string              `toml:"blocked_commands,omitempty" json:"blocked_commands,omitempty"`
	Hooks              HooksConfig           `toml:"hooks,omitempty" json:"hooks,omitempty"`
	Telegram           TelegramConfig        `toml:"telegram,omitempty" json:"telegram,omitempty"`
	PRWorkflow         PRWorkflowConfig      `toml:"pr_workflow,omitempty" json:"pr_workflow,omitempty"`
	Memory             MemoryConfig          `toml:"memory,omitempty" json:"memory,omitempty"`
	Skills             SkillsConfig          `toml:"skills,omitempty" json:"skills,omitempty"`
	Instincts          InstinctsConfig       `toml:"instincts,omitempty" json:"instincts,omitempty"`
	Repos              map[string]RepoConfig `toml:"repos,omitempty" json:"repos,omitempty"`
}

// DefaultConfig returns built-in defaults.
func DefaultConfig() Config {
	return Config{
		HeavyModel:      "gemini-4-neon-high",
		FastModel:       "gemini-3.8-flash-medium",
		HeavyChain:      []string{"gemini-4-neon-high", "claude-opus-5-5-high", "gemini-4-argon-high"},
		FastChain:       []string{"gemini-3.8-flash-medium", "gemini-3.8-flash-high", "gemini-4-carbon-medium"},
		MaxIter:         5,
		IterDelaySec:    5,
		PrintTimeout:    "20m",
		CoderMode:       "accept-edits",
		ReadOnlyMode:    "",
		ResetEvery:      3,
		SkipPermissions: true,
		Notifications:   true,
		ContextWindow:   200000,
		AutoCompactPct:  75,
		Caveman:         CavemanFull,
		TokenCompress:   true,
		Effort:          "",
		EconomyMode:     false,
		MouseCapture:    true,
		ProtectedPaths:  []string{".env", ".env.*", "secrets/**"},
		BlockedCommands: []string{"rm -rf /", "DROP TABLE", "terraform apply", "kubectl delete"},
		PRWorkflow: PRWorkflowConfig{
			BaseBranch:        "development",
			MaxReviewRounds:   3,
			CIPollTimeoutSec:  300,
			CIPollIntervalSec: 10,
		},
		Memory: MemoryConfig{Backend: MemoryBackendOff, MaxBytes: DefaultMemoryMaxBytes},
		Skills: SkillsConfig{MaxSkills: DefaultSkillsMaxSkills, MaxBytes: DefaultSkillsMaxBytes},
		Instincts: InstinctsConfig{
			Enabled:          false,
			MaxBytes:         DefaultInstinctsMaxBytes,
			MinConfidence:    DefaultInstinctsMinConfidence,
			EvolveConfidence: DefaultInstinctsEvolveConfidence,
		},
		Repos: map[string]RepoConfig{},
	}
}

// SetProviderOverride applies a CLI/env provider override, marking the config
// so non-overridden model defaults switch cleanly to the new provider.
func (c *Config) SetProviderOverride(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(c.Provider), name) {
		c.providerOverridden = true
	}
	c.Provider = name
}

// SetHeavyModel applies an explicit CLI/env heavy model override.
func (c *Config) SetHeavyModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.HeavyModel = model
	c.heavyExplicit = true
	c.heavyCLI = true
}

// SetFastModel applies an explicit CLI/env fast model override.
func (c *Config) SetFastModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.FastModel = model
	c.fastExplicit = true
	c.fastCLI = true
}

// SetPlannerModel applies an explicit planner phase model override.
func (c *Config) SetPlannerModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.PlannerModel = model
}

// SetCoderModel applies an explicit coder (execute) phase model override.
func (c *Config) SetCoderModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.CoderModel = model
}

// EffectiveBinaryFor returns the configured provider binary path override for
// the target provider, falling back to legacy AgyBin only when the provider is
// empty or "agy".
func (c Config) EffectiveBinaryFor(provider string) string {
	if p := strings.TrimSpace(c.ProviderBin); p != "" {
		return p
	}
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" || p == "agy" {
		return strings.TrimSpace(c.AgyBin)
	}
	return ""
}

// EffectiveBinary returns the configured provider binary path override,
// falling back to legacy AgyBin only when c.Provider is empty or "agy".
func (c Config) EffectiveBinary() string {
	return c.EffectiveBinaryFor(c.Provider)
}

func isBuiltInDefaultModel(model string, heavy bool) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return true
	}
	def := DefaultConfig()
	if heavy && model == def.HeavyModel {
		return true
	}
	if !heavy && model == def.FastModel {
		return true
	}
	for _, name := range runner.RegisteredProviders() {
		p, ok := runner.GetProvider(name)
		if !ok {
			continue
		}
		ph, pf, _, _ := p.DefaultModels()
		if heavy && model == ph {
			return true
		}
		if !heavy && model == pf {
			return true
		}
	}
	return false
}

func isBuiltInDefaultChain(chain []string, heavy bool) bool {
	if len(chain) == 0 {
		return true
	}
	def := DefaultConfig()
	if heavy && slicesEqual(chain, def.HeavyChain) {
		return true
	}
	if !heavy && slicesEqual(chain, def.FastChain) {
		return true
	}
	for _, name := range runner.RegisteredProviders() {
		p, ok := runner.GetProvider(name)
		if !ok {
			continue
		}
		_, _, phc, pfc := p.DefaultModels()
		if heavy && slicesEqual(chain, phc) {
			return true
		}
		if !heavy && slicesEqual(chain, pfc) {
			return true
		}
	}
	return false
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ApplyProviderDefaults updates HeavyModel/FastModel/Chains to the provider's
// defaults when the user has not explicitly overridden each model (or when
// force is true, or when CLI --provider overrode the configured provider).
func (c *Config) ApplyProviderDefaults(p runner.Provider, force bool) {
	if p == nil {
		return
	}
	heavy, fast, hChain, fChain := p.DefaultModels()
	replaceHeavy := force ||
		(c.providerOverridden && !c.heavyCLI) ||
		(!c.heavyExplicit && (c.HeavyModel == "" || isBuiltInDefaultModel(c.HeavyModel, true)))
	replaceFast := force ||
		(c.providerOverridden && !c.fastCLI) ||
		(!c.fastExplicit && (c.FastModel == "" || isBuiltInDefaultModel(c.FastModel, false)))

	if replaceHeavy {
		modelChanged := heavy != "" && c.HeavyModel != heavy
		if heavy != "" {
			c.HeavyModel = heavy
		}
		if len(hChain) > 0 && (force || c.providerOverridden || modelChanged || isBuiltInDefaultChain(c.HeavyChain, true)) {
			c.HeavyChain = append([]string(nil), hChain...)
		}
	} else if len(hChain) > 0 && (c.providerOverridden || isBuiltInDefaultChain(c.HeavyChain, true)) {
		c.HeavyChain = buildModelChain(c.HeavyModel, hChain)
	}

	if replaceFast {
		modelChanged := fast != "" && c.FastModel != fast
		if fast != "" {
			c.FastModel = fast
		}
		if len(fChain) > 0 && (force || c.providerOverridden || modelChanged || isBuiltInDefaultChain(c.FastChain, false)) {
			c.FastChain = append([]string(nil), fChain...)
		}
	} else if len(fChain) > 0 && (c.providerOverridden || isBuiltInDefaultChain(c.FastChain, false)) {
		c.FastChain = buildModelChain(c.FastModel, fChain)
	}

	if force {
		c.heavyExplicit = false
		c.fastExplicit = false
		c.heavyCLI = false
		c.fastCLI = false
		c.providerOverridden = false
	}
	c.normalize()
}

// MaxSafePrintTimeout caps per-turn agy duration below 30m (25m + 2m guard < 30m)
// so agy 1.5.22-1.5.24 cannot trigger its forced 30m idle wake-up loop.
const MaxSafePrintTimeout = 25 * time.Minute

// PrintTimeoutDuration parses PrintTimeout (default 20m, capped at MaxSafePrintTimeout).
func (c Config) PrintTimeoutDuration() time.Duration {
	if d, err := time.ParseDuration(c.PrintTimeout); err == nil && d > 0 {
		if d > MaxSafePrintTimeout {
			return MaxSafePrintTimeout
		}
		return d
	}
	return 20 * time.Minute
}

// IterDelay returns the pause between iterations.
func (c Config) IterDelay() time.Duration {
	if c.IterDelaySec < 0 {
		return 0
	}
	return time.Duration(c.IterDelaySec) * time.Second
}

// repoConfigFor returns the matching RepoConfig for repo.Cwd or repo.Root.
func (c Config) repoConfigFor(r RepoInfo) (RepoConfig, bool) {
	if len(c.Repos) == 0 {
		return RepoConfig{}, false
	}
	for _, key := range []string{r.Cwd, r.Root} {
		if key == "" {
			continue
		}
		if rc, ok := c.Repos[key]; ok {
			return rc, true
		}
		clean := filepath.Clean(key)
		if rc, ok := c.Repos[clean]; ok {
			return rc, true
		}
	}
	return RepoConfig{}, false
}

// VerifyCmdForRepo returns a configured verify_cmd for repo.Cwd or repo.Root.
func (c Config) VerifyCmdForRepo(r RepoInfo) string {
	if rc, ok := c.repoConfigFor(r); ok && strings.TrimSpace(rc.VerifyCmd) != "" {
		return strings.TrimSpace(rc.VerifyCmd)
	}
	return ""
}

// EffectiveGuardrails merges global and per-repo protected_paths and
// blocked_commands, removing global rules listed in per-repo
// exclude_protected_paths / exclude_blocked_commands (trimmed,
// case-insensitive exact match). Explicit per-repo rules always win.
func (c Config) EffectiveGuardrails(r RepoInfo) Guardrails {
	rc, hasRepo := c.repoConfigFor(r)

	exclP := map[string]bool{}
	exclC := map[string]bool{}
	if hasRepo {
		for _, it := range rc.ExcludeProtectedPaths {
			if k := strings.ToLower(strings.TrimSpace(it)); k != "" {
				exclP[k] = true
			}
		}
		for _, it := range rc.ExcludeBlockedCommands {
			if k := strings.ToLower(strings.TrimSpace(it)); k != "" {
				exclC[k] = true
			}
		}
	}

	merge := func(global, local []string, exclude map[string]bool) []string {
		var out []string
		seen := map[string]bool{}
		add := func(it string) {
			it = strings.TrimSpace(it)
			if it == "" {
				return
			}
			key := strings.ToLower(it)
			if seen[key] {
				return
			}
			seen[key] = true
			out = append(out, it)
		}
		for _, it := range global {
			if k := strings.ToLower(strings.TrimSpace(it)); k != "" && exclude[k] {
				continue
			}
			add(it)
		}
		for _, it := range local {
			add(it)
		}
		return out
	}

	return Guardrails{
		ProtectedPaths:  merge(c.ProtectedPaths, rc.ProtectedPaths, exclP),
		BlockedCommands: merge(c.BlockedCommands, rc.BlockedCommands, exclC),
	}
}

// EffectiveHooks returns merged lifecycle hooks (per-repo overrides global per event).
func (c Config) EffectiveHooks(r RepoInfo) HooksConfig {
	h := c.Hooks
	if rc, ok := c.repoConfigFor(r); ok {
		if strings.TrimSpace(rc.Hooks.PreVerify) != "" {
			h.PreVerify = strings.TrimSpace(rc.Hooks.PreVerify)
		}
		if strings.TrimSpace(rc.Hooks.PostCode) != "" {
			h.PostCode = strings.TrimSpace(rc.Hooks.PostCode)
		}
		if strings.TrimSpace(rc.Hooks.OnDone) != "" {
			h.OnDone = strings.TrimSpace(rc.Hooks.OnDone)
		}
		if strings.TrimSpace(rc.Hooks.OnFail) != "" {
			h.OnFail = strings.TrimSpace(rc.Hooks.OnFail)
		}
	}
	return h
}

// EffectiveHeavyChain returns the deduplicated fallback chain for heavy roles,
// always starting with HeavyModel.
func (c Config) EffectiveHeavyChain() []string {
	return buildModelChain(c.HeavyModel, c.HeavyChain)
}

// EffectiveFastChain returns the deduplicated fallback chain for fast roles,
// always starting with FastModel.
func (c Config) EffectiveFastChain() []string {
	return buildModelChain(c.FastModel, c.FastChain)
}

// EffectivePlannerModel returns PlannerModel if configured, otherwise HeavyModel.
func (c Config) EffectivePlannerModel() string {
	if m := strings.TrimSpace(c.PlannerModel); m != "" {
		return m
	}
	return c.HeavyModel
}

// EffectivePlannerChain returns the fallback chain for the planner phase,
// always starting with EffectivePlannerModel().
func (c Config) EffectivePlannerChain() []string {
	return buildModelChain(c.EffectivePlannerModel(), c.HeavyChain)
}

func buildModelChain(primary string, chain []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	add(primary)
	for _, m := range chain {
		add(m)
	}
	return out
}

func (c *Config) normalize() {
	c.PlannerModel = strings.TrimSpace(c.PlannerModel)
	c.CoderModel = strings.TrimSpace(c.CoderModel)
	d := DefaultConfig()
	if c.HeavyModel == "" {
		if len(c.HeavyChain) > 0 && c.HeavyChain[0] != "" {
			c.HeavyModel = c.HeavyChain[0]
		} else {
			c.HeavyModel = d.HeavyModel
		}
	}
	if c.FastModel == "" {
		if len(c.FastChain) > 0 && c.FastChain[0] != "" {
			c.FastModel = c.FastChain[0]
		} else {
			c.FastModel = d.FastModel
		}
	}
	if len(c.HeavyChain) == 0 {
		c.HeavyChain = append([]string(nil), d.HeavyChain...)
	}
	c.HeavyChain = buildModelChain(c.HeavyModel, c.HeavyChain)
	if len(c.FastChain) == 0 {
		c.FastChain = append([]string(nil), d.FastChain...)
	}
	c.FastChain = buildModelChain(c.FastModel, c.FastChain)
	if c.MaxIter <= 0 {
		c.MaxIter = d.MaxIter
	}
	if c.MaxSessionTokens < 0 {
		c.MaxSessionTokens = 0
	}
	if c.PrintTimeout == "" {
		c.PrintTimeout = d.PrintTimeout
	}
	if c.ResetEvery <= 0 {
		c.ResetEvery = d.ResetEvery
	}
	if c.ContextWindow <= 0 {
		c.ContextWindow = d.ContextWindow
	}
	if c.AutoCompactPct <= 0 {
		c.AutoCompactPct = d.AutoCompactPct
	}
	if c.Caveman == "" {
		c.Caveman = d.Caveman
	}
	c.Telegram.Token = strings.TrimSpace(c.Telegram.Token)
	if c.Telegram.PollTimeoutSec <= 0 {
		c.Telegram.PollTimeoutSec = 25
	}
	if strings.TrimSpace(c.PRWorkflow.BaseBranch) == "" {
		c.PRWorkflow.BaseBranch = d.PRWorkflow.BaseBranch
	}
	if c.PRWorkflow.MaxReviewRounds <= 0 {
		c.PRWorkflow.MaxReviewRounds = d.PRWorkflow.MaxReviewRounds
	}
	if c.PRWorkflow.CIPollTimeoutSec <= 0 {
		c.PRWorkflow.CIPollTimeoutSec = d.PRWorkflow.CIPollTimeoutSec
	}
	if c.PRWorkflow.CIPollIntervalSec <= 0 {
		c.PRWorkflow.CIPollIntervalSec = d.PRWorkflow.CIPollIntervalSec
	}
	if b, ok := NormalizeMemoryBackend(c.Memory.Backend); ok {
		c.Memory.Backend = b
	} else {
		c.Memory.Backend = MemoryBackendOff
	}
	if c.Memory.MaxBytes <= 0 {
		c.Memory.MaxBytes = DefaultMemoryMaxBytes
	}
	c.Skills.MaxSkills = c.Skills.EffectiveMaxSkills()
	c.Skills.MaxBytes = c.Skills.EffectiveMaxBytes()
	c.Instincts.MaxBytes = c.Instincts.EffectiveMaxBytes()
	c.Instincts.MinConfidence = c.Instincts.EffectiveMinConfidence()
	c.Instincts.EvolveConfidence = c.Instincts.EffectiveEvolveConfidence()
	if c.Repos == nil {
		c.Repos = map[string]RepoConfig{}
	}
}

// DataDir is ~/.local/share/orbit (honours ORBIT_HOME / XDG_DATA_HOME).
func DataDir() string {
	if p := os.Getenv("ORBIT_HOME"); p != "" {
		return p
	}
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "orbit")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "orbit")
}

// ConfigPath returns the global TOML config path (~/.config/orbit/config.toml).
func ConfigPath() string {
	if p := os.Getenv("ORBIT_CONFIG"); p != "" {
		return p
	}
	if h := os.Getenv("ORBIT_HOME"); h != "" {
		return filepath.Join(h, "config.toml")
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "orbit", "config.toml")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "orbit", "config.toml")
}

// ConfigDir returns ~/.config/orbit (or the directory holding ConfigPath()).
func ConfigDir() string {
	return filepath.Dir(ConfigPath())
}

// CommandsDir returns ~/.config/orbit/commands.
func CommandsDir() string {
	return filepath.Join(ConfigDir(), "commands")
}

// RulesDir returns ~/.config/orbit/rules (per-repo persistent correction rules).
func RulesDir() string {
	return filepath.Join(ConfigDir(), "rules")
}

// SkillsDir returns ~/.config/orbit/skills (on-demand ECC SKILL.md packs).
func SkillsDir() string {
	return filepath.Join(ConfigDir(), "skills")
}

// InstinctsDir returns ~/.local/share/orbit/instincts.
func InstinctsDir() string {
	return filepath.Join(DataDir(), "instincts")
}

// HistoryPath returns ~/.local/share/orbit/history.jsonl.
func HistoryPath() string {
	return filepath.Join(DataDir(), "history.jsonl")
}

// StatusDir returns ~/.local/share/orbit/status.
func StatusDir() string {
	return filepath.Join(DataDir(), "status")
}

// ExportsDir returns ~/.local/share/orbit/exports.
func ExportsDir() string {
	return filepath.Join(DataDir(), "exports")
}

// StatsPath returns ~/.local/share/orbit/stats.json.
func StatsPath() string {
	return filepath.Join(DataDir(), "stats.json")
}

// MemoryDir returns ~/.local/share/orbit/memory.
func MemoryDir() string {
	return filepath.Join(DataDir(), "memory")
}

func legacyConfigPath() string { return filepath.Join(DataDir(), "config.json") }

// LoadConfig reads ~/.config/orbit/config.toml (creating a default file on
// first run if missing), then applies environment variable overrides.
func LoadConfig() Config {
	c, _ := LoadConfigWithErr(true)
	return c
}

// LoadConfigWithErr loads ~/.config/orbit/config.toml and returns any TOML
// syntax error. When createIfMissing is false, no default config is written.
func LoadConfigWithErr(createIfMissing bool) (Config, error) {
	c := DefaultConfig()
	cfgPath := ConfigPath()
	var decodeErr error
	if _, err := os.Stat(cfgPath); err == nil {
		// Clear default chains so explicit empty/custom lists from TOML win cleanly.
		defProtected := c.ProtectedPaths
		defBlocked := c.BlockedCommands
		c.HeavyChain = nil
		c.FastChain = nil
		c.HeavyModel = ""
		c.FastModel = ""
		c.ProtectedPaths = nil
		c.BlockedCommands = nil
		md, derr := toml.DecodeFile(cfgPath, &c)
		if derr != nil {
			decodeErr = derr
		} else {
			if md.IsDefined("heavy_model") && strings.TrimSpace(c.HeavyModel) != "" && !isBuiltInDefaultModel(c.HeavyModel, true) {
				c.heavyExplicit = true
			}
			if md.IsDefined("fast_model") && strings.TrimSpace(c.FastModel) != "" && !isBuiltInDefaultModel(c.FastModel, false) {
				c.fastExplicit = true
			}
			if !md.IsDefined("protected_paths") {
				c.ProtectedPaths = defProtected
			}
			if !md.IsDefined("blocked_commands") {
				c.BlockedCommands = defBlocked
			}
		}
	} else {
		if b, err := os.ReadFile(legacyConfigPath()); err == nil {
			_ = json.Unmarshal(b, &c)
		}
		c.normalize()
		if createIfMissing {
			_ = SaveConfig(c)
		}
	}
	if v := strings.TrimSpace(os.Getenv("ORBIT_PROVIDER")); v != "" {
		c.SetProviderOverride(v)
	}
	if v := strings.TrimSpace(os.Getenv("ORBIT_PROVIDER_BIN")); v != "" {
		c.ProviderBin = v
	}
	if v := os.Getenv("ORBIT_HEAVY"); v != "" {
		c.SetHeavyModel(v)
	}
	if v := os.Getenv("ORBIT_FAST"); v != "" {
		c.SetFastModel(v)
	}
	if v, err := strconv.Atoi(os.Getenv("ORBIT_MAX_ITER")); err == nil && v > 0 {
		c.MaxIter = v
	}
	if raw := strings.TrimSpace(os.Getenv("ORBIT_MAX_SESSION_TOKENS")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			c.MaxSessionTokens = v
		}
	}
	if os.Getenv("ORBIT_SKIP_PERMISSIONS") == "1" {
		c.SkipPermissions = true
	}
	if v := strings.TrimSpace(os.Getenv("ORBIT_TELEGRAM_TOKEN")); v != "" {
		c.Telegram.Token = v
		c.Telegram.Enabled = true
	}
	if v := strings.TrimSpace(os.Getenv("ORBIT_MEMORY")); v != "" {
		if b, ok := NormalizeMemoryBackend(v); ok {
			c.Memory.Backend = b
		}
	}
	if b, ok := parseBoolEnv(os.Getenv("ORBIT_SKILLS")); ok {
		c.Skills.Enabled = &b
	}
	if b, ok := parseBoolEnv(os.Getenv("ORBIT_INSTINCTS")); ok {
		c.Instincts.Enabled = b
	}
	c.normalize()
	return c, decodeErr
}

func parseBoolEnv(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "on", "yes":
		return true, true
	case "0", "false", "off", "no":
		return false, true
	default:
		return false, false
	}
}

// SaveConfig persists c to ~/.config/orbit/config.toml.
func SaveConfig(c Config) error {
	c.normalize()
	p := ConfigPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString("# orbit global configuration (zero repo clutter)\n")
	buf.WriteString("# Per-repo verify override example:\n")
	buf.WriteString("# [repos.\"/path/to/repo\"]\n")
	buf.WriteString("# verify_cmd = \"make lint ;; make test\"\n\n")
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(c); err != nil {
		return err
	}
	return writeFileAtomic(p, buf.Bytes())
}

// LoadRepoConventions reads AGENTS.md and CLAUDE.md from the target repository
// root (and cwd if distinct) along with global/per-repo user rules.
func LoadRepoConventions(r RepoInfo) string {
	return LoadRepoConventionsForTask(r, "")
}

// LoadRepoConventionsForTask loads repository conventions and filters domain-specific
// global user rules to those relevant to task, reducing prompt bloat per turn.
func LoadRepoConventionsForTask(r RepoInfo, task string) string {
	dirs := []string{r.Root}
	if r.Cwd != "" && r.Cwd != r.Root {
		dirs = append(dirs, r.Cwd)
	}
	seen := map[string]bool{}
	var sections []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
			p := filepath.Join(d, name)
			if seen[p] {
				continue
			}
			seen[p] = true
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			txt := strings.TrimSpace(string(b))
			if txt == "" {
				continue
			}
			rel := name
			if d != r.Root && r.Root != "" {
				if rpath, err := filepath.Rel(r.Root, p); err == nil {
					rel = rpath
				}
			}
			sections = append(sections, "### "+rel+"\n"+runner.TruncateMiddle(txt, 10*1024))
		}
	}
	if globalRules := LoadGlobalRulesForTask(task); globalRules != "" {
		sections = append(sections, globalRules)
	}
	if rules := LoadRepoRules(r); rules != "" {
		sections = append(sections, rules)
	}
	if len(sections) == 0 {
		return ""
	}
	return "# REPOSITORY & USER CONVENTIONS (auto-loaded)\n" + strings.Join(sections, "\n\n")
}

// RepoConventionFiles lists the relative paths of detected convention files
// (AGENTS.md / CLAUDE.md) for `/context` display.
func RepoConventionFiles(r RepoInfo) []string {
	dirs := []string{r.Root}
	if r.Cwd != "" && r.Cwd != r.Root {
		dirs = append(dirs, r.Cwd)
	}
	seen := map[string]bool{}
	var names []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
			p := filepath.Join(d, name)
			if seen[p] {
				continue
			}
			seen[p] = true
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() > 0 {
				rel := name
				if d != r.Root && r.Root != "" {
					if rpath, err := filepath.Rel(r.Root, p); err == nil {
						rel = rpath
					}
				}
				names = append(names, rel)
			}
		}
	}
	return names
}

// RepoInfo describes the directory orbit was started in.
type RepoInfo struct {
	Cwd          string // working directory (agy + verifier run here)
	Root         string // git toplevel, or Cwd
	Name         string
	Branch       string
	Hash         string
	IsGit        bool
	IsWorktree   bool
	WorktreeName string
	MainRepo     string
	Staged       int
	Modified     int
	Untracked    int
}

// DetectRepo inspects cwd.
func DetectRepo(cwd string) RepoInfo {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	r := RepoInfo{Cwd: abs, Root: abs}
	if out, err := gitOut(abs, "rev-parse", "--show-toplevel"); err == nil && out != "" {
		r.Root = out
		r.IsGit = true
		r.Branch = currentBranch(abs)
		r.IsWorktree, r.WorktreeName, r.MainRepo = detectWorktree(abs)
		r.Staged, r.Modified, r.Untracked = GitDirtyCounts(abs)
	}
	r.Name = filepath.Base(r.Root)
	if r.Cwd != r.Root {
		if rel, err := filepath.Rel(r.Root, r.Cwd); err == nil {
			r.Name += "/" + rel
		}
	}
	sum := sha256.Sum256([]byte(r.Cwd))
	r.Hash = hex.EncodeToString(sum[:])[:12]
	return r
}

func detectWorktree(dir string) (isWT bool, name string, mainRepo string) {
	gitDir, err1 := gitOut(dir, "rev-parse", "--git-dir")
	commonDir, err2 := gitOut(dir, "rev-parse", "--git-common-dir")
	if err1 != nil || err2 != nil || gitDir == "" || commonDir == "" {
		return false, "", ""
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	gitDir = filepath.Clean(gitDir)
	commonDir = filepath.Clean(commonDir)
	if gitDir == commonDir {
		return false, "", ""
	}
	return true, filepath.Base(gitDir), filepath.Dir(commonDir)
}

func currentBranch(dir string) string {
	if out, err := gitOut(dir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && out != "" && out != "HEAD" {
		return out
	}
	if out, err := gitOut(dir, "symbolic-ref", "--short", "HEAD"); err == nil && out != "" {
		return out
	}
	if out, err := gitOut(dir, "rev-parse", "--short", "HEAD"); err == nil && out != "" {
		return "@" + out
	}
	return "-"
}

// RefreshBranch re-reads the current git branch and working tree dirty counts.
func (r *RepoInfo) RefreshBranch() {
	if r.IsGit {
		r.Branch = currentBranch(r.Cwd)
		r.Staged, r.Modified, r.Untracked = GitDirtyCounts(r.Cwd)
	}
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Chmod(0o644); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

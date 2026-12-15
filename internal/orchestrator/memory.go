package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

const (
	MemoryBackendOff       = "off"
	MemoryBackendLocal     = "local"
	DefaultMemoryMaxBytes  = 4 * 1024
	MinMemoryMaxBytes      = 256
	MemorySummaryFilename  = "memory_summary.md"
	MemoryRolloutDirname   = "rollouts"
	MemorySummarizeTimeout = 90 * time.Second
	maxMemoryDiskBytes     = 2 * 1024 * 1024
)

var (
	// ErrMemoryMissing is returned when memory_summary.md does not exist yet.
	ErrMemoryMissing = errors.New("memory summary not found")
	// ErrMemoryCorrupt is returned when memory_summary.md is unreadable, empty, binary, or invalid UTF-8.
	ErrMemoryCorrupt = errors.New("memory summary corrupt")
)

// NormalizeMemoryBackend normalizes a memory backend value ("off" or "local").
func NormalizeMemoryBackend(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "0", "false", "none":
		return MemoryBackendOff, true
	case "local", "on", "1", "true":
		return MemoryBackendLocal, true
	default:
		return "", false
	}
}

func repoMemoryKey(r RepoInfo) string {
	if h := strings.TrimSpace(r.Hash); h != "" {
		return h
	}
	base := strings.TrimSpace(r.Root)
	if base == "" {
		base = strings.TrimSpace(r.Cwd)
	}
	if base == "" {
		return "default"
	}
	sum := sha256.Sum256([]byte(base))
	return hex.EncodeToString(sum[:8])
}

// RepoMemoryDir returns ~/.local/share/orbit/memory/<repo-hash>.
func RepoMemoryDir(r RepoInfo) string {
	return filepath.Join(MemoryDir(), repoMemoryKey(r))
}

// MemorySummaryPath returns ~/.local/share/orbit/memory/<repo-hash>/memory_summary.md.
func MemorySummaryPath(r RepoInfo) string {
	return filepath.Join(RepoMemoryDir(r), MemorySummaryFilename)
}

// MemoryRolloutPath returns ~/.local/share/orbit/memory/<repo-hash>/rollouts/<session-id>.md.
func MemoryRolloutPath(r RepoInfo, sessionID string) string {
	id := filepath.Base(strings.TrimSpace(sessionID))
	if id == "" || id == "." || id == string(filepath.Separator) {
		id = "session"
	}
	return filepath.Join(RepoMemoryDir(r), MemoryRolloutDirname, id+".md")
}

// ReadRepoMemory reads memory_summary.md for r, rejecting directories, oversized files,
// NUL bytes, invalid UTF-8, and empty files, and caps the returned text to maxBytes.
func ReadRepoMemory(r RepoInfo, maxBytes int) (string, error) {
	p := MemorySummaryPath(r)
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", ErrMemoryMissing
		}
		return "", fmt.Errorf("%w: %v", ErrMemoryCorrupt, err)
	}
	if info.IsDir() || info.Size() > maxMemoryDiskBytes {
		return "", ErrMemoryCorrupt
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrMemoryCorrupt, err)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", ErrMemoryCorrupt
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return "", ErrMemoryCorrupt
	}
	clean, _ := RedactSecrets(trimmed)
	if maxBytes > 0 && len(clean) > maxBytes {
		clean = runner.TruncateMiddle(clean, maxBytes)
	}
	return clean, nil
}

// LoadRepoMemorySection returns a prompt-ready memory section strictly capped at maxBytes.
func LoadRepoMemorySection(r RepoInfo, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMemoryMaxBytes
	}
	const header = "# REPO MEMORY (local memory_summary.md)\n"
	bodyCap := maxBytes - len(header)
	if bodyCap < 64 {
		bodyCap = maxBytes
	}
	body, err := ReadRepoMemory(r, bodyCap)
	if err != nil {
		return "", err
	}
	sec := header + body
	if len(sec) > maxBytes {
		sec = runner.TruncateMiddle(sec, maxBytes)
	}
	return sec, nil
}

// WriteRepoMemory atomically writes memory_summary.md for r after secret redaction and size capping.
func WriteRepoMemory(r RepoInfo, content string, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMemoryMaxBytes
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return "", errors.New("empty memory summary")
	}
	clean, _ := RedactSecrets(trimmed)
	if maxBytes > 1 && len(clean)+1 > maxBytes {
		clean = runner.TruncateMiddle(clean, maxBytes-1)
	} else if len(clean) > maxBytes {
		clean = runner.TruncateMiddle(clean, maxBytes)
	}
	dir := RepoMemoryDir(r)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := MemorySummaryPath(r)
	if err := writeFileAtomic(p, []byte(clean+"\n")); err != nil {
		return "", err
	}
	return p, nil
}

// ClearRepoMemory deletes memory_summary.md and stored rollouts for r.
func ClearRepoMemory(r RepoInfo) error {
	p := MemorySummaryPath(r)
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.RemoveAll(filepath.Join(RepoMemoryDir(r), MemoryRolloutDirname)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// BuildSessionRolloutDigest builds a deterministic, redacted markdown digest of a finished session.
func BuildSessionRolloutDigest(s *Session, cwd string) string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Session ")
	b.WriteString(s.ID)
	b.WriteString("\n- Task: ")
	b.WriteString(oneLineStr(s.Task, 300))
	b.WriteString(fmt.Sprintf("\n- Status: %s | Verdict: %s | Iterations: %d/%d\n", s.Status, s.Verdict, s.CompletedIter, s.MaxIter))

	if len(s.Attempts) > 0 {
		b.WriteString("\n### Iteration Attempts\n")
		for _, a := range s.Attempts {
			b.WriteString(fmt.Sprintf("- iter %d (%s): %s — %s\n", a.Iter, a.Model, a.Outcome, oneLineStr(a.Summary, 160)))
		}
	}
	if spec := strings.TrimSpace(s.ReadDoc("SPEC.md")); spec != "" {
		b.WriteString("\n### SPEC.md\n")
		b.WriteString(runner.TruncateMiddle(spec, 2048))
		b.WriteByte('\n')
	}
	if plan := strings.TrimSpace(s.ReadDoc("PLAN.md")); plan != "" {
		b.WriteString("\n### PLAN.md\n")
		b.WriteString(runner.TruncateMiddle(plan, 2048))
		b.WriteByte('\n')
	}
	if sum := strings.TrimSpace(s.ReadDoc("SUMMARY.md")); sum != "" {
		b.WriteString("\n### SUMMARY.md\n")
		b.WriteString(runner.TruncateMiddle(sum, 2048))
		b.WriteByte('\n')
	}
	if cwd != "" {
		if stat := strings.TrimSpace(GitDiffStat(cwd)); stat != "" && stat != "(no changes)" {
			b.WriteString("\n### git diff --stat\n")
			b.WriteString(runner.TruncateMiddle(stat, 1024))
			b.WriteByte('\n')
		}
	}
	out, _ := RedactSecrets(b.String())
	if len(out) > 16*1024 {
		out = runner.TruncateMiddle(out, 16*1024)
	}
	return out
}

// SetMemoryBackend switches memory.backend ("off" | "local") and persists config.
func (e *Engine) SetMemoryBackend(backend string) (string, error) {
	norm, ok := NormalizeMemoryBackend(backend)
	if !ok {
		return "", fmt.Errorf("invalid memory backend %q (expected off or local)", backend)
	}
	e.mu.Lock()
	e.cfg.Memory.Backend = norm
	e.cfg.normalize()
	cfg := e.cfg
	delete(e.warned, "memory_read")
	e.mu.Unlock()
	_ = SaveConfig(cfg)
	e.emitStatus()
	return norm, nil
}

// SetMemoryMaxBytes sets memory.max_bytes (>= MinMemoryMaxBytes) and persists config.
func (e *Engine) SetMemoryMaxBytes(maxBytes int) (int, error) {
	if maxBytes < MinMemoryMaxBytes {
		return 0, fmt.Errorf("memory max_bytes must be >= %d", MinMemoryMaxBytes)
	}
	e.mu.Lock()
	e.cfg.Memory.MaxBytes = maxBytes
	e.cfg.normalize()
	cfg := e.cfg
	e.mu.Unlock()
	_ = SaveConfig(cfg)
	e.emitStatus()
	return cfg.Memory.MaxBytes, nil
}

// ClearRepoMemory deletes persisted local memory for the current repository.
func (e *Engine) ClearRepoMemory() error {
	if err := ClearRepoMemory(e.Repo()); err != nil {
		return err
	}
	e.mu.Lock()
	delete(e.warned, "memory_read")
	e.mu.Unlock()
	e.emitStatus()
	return nil
}

func (e *Engine) memorySection() string {
	cfg := e.Config()
	if !cfg.Memory.IsLocal() {
		return ""
	}
	sec, err := LoadRepoMemorySection(e.Repo(), cfg.Memory.EffectiveMaxBytes())
	if err != nil {
		e.warnOnce("memory_read", "⚠ Local memory skipped (%v) — continuing without memory injection.", err)
		return ""
	}
	return sec
}

func (e *Engine) memorySummarizeTimeout() time.Duration {
	e.mu.Lock()
	d := e.memoryTimeout
	e.mu.Unlock()
	if d > 0 {
		return d
	}
	return MemorySummarizeTimeout
}

func (e *Engine) updateSessionMemory(ctx context.Context, s *Session) {
	cfg := e.Config()
	if !cfg.Memory.IsLocal() || s == nil {
		return
	}
	repo := e.Repo()
	digest := BuildSessionRolloutDigest(s, repo.Cwd)
	if strings.TrimSpace(digest) == "" {
		return
	}
	rolloutPath := MemoryRolloutPath(repo, s.ID)
	if err := os.MkdirAll(filepath.Dir(rolloutPath), 0o755); err != nil {
		e.info(LWarn, "⚠ Local memory rollout dir failed (%v) — continuing.", err)
	} else if err := writeFileAtomic(rolloutPath, []byte(digest+"\n")); err != nil {
		e.info(LWarn, "⚠ Local memory rollout write failed (%v) — continuing.", err)
	}

	maxBytes := cfg.Memory.EffectiveMaxBytes()
	existing, err := ReadRepoMemory(repo, maxBytes)
	if err != nil && !errors.Is(err, ErrMemoryMissing) {
		e.info(LWarn, "⚠ Existing local memory unreadable (%v) — rebuilding summary.", err)
		existing = ""
	}

	prompt := prompts.BuildMemorySummarizePrompt(repo.Name, existing, digest, maxBytes)
	timeout := e.memorySummarizeTimeout()
	if ctx == nil {
		ctx = context.Background()
	}
	mctx, cancel := context.WithTimeout(ctx, timeout)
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

	res, err := runFn(mctx, runner.Options{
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
		e.info(LWarn, "⚠ Local memory summarization failed (%v) — keeping existing summary.", err)
		return
	}
	if !res.OK() || strings.TrimSpace(res.Response) == "" {
		e.info(LWarn, "⚠ Local memory summarization returned empty/failed result — keeping existing summary.")
		return
	}
	if _, err := WriteRepoMemory(repo, res.Response, maxBytes); err != nil {
		e.info(LWarn, "⚠ Local memory summary write failed (%v) — keeping existing summary.", err)
		return
	}
	e.mu.Lock()
	delete(e.warned, "memory_read")
	e.mu.Unlock()
}

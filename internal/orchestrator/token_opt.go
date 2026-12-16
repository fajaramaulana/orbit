package orchestrator

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/fajaramaulana/orbit/internal/prompts"
)

// Caveman output verbosity levels (inspired by the Caveman token-saving pattern).
const (
	CavemanOff   = "off"
	CavemanLite  = "lite"
	CavemanFull  = "full"
	CavemanUltra = "ultra"
)

var (
	ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\][^\x07]*\x07`)
	goPassLineRe = regexp.MustCompile(`^(?:=== RUN\s+|--- PASS:\s+|PASS$|ok\s+\S+|\?\s+\S+\s+\[no test files\]|=== PAUSE\s+|=== CONT\s+)`)
	jsPassLineRe = regexp.MustCompile(`^(?:\s*[✓✔]\s+|\s*PASS\s+\S+)`)
)

// NormalizeCaveman validates and normalizes a caveman level.
func NormalizeCaveman(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "0", "false", "normal":
		return CavemanOff, true
	case "lite", "light", "1":
		return CavemanLite, true
	case "full", "on", "true", "2":
		return CavemanFull, true
	case "ultra", "max", "3":
		return CavemanUltra, true
	default:
		return "", false
	}
}

// NormalizeEffort validates an agy --effort level.
func NormalizeEffort(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto", "default", "off":
		return "", true
	case "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(s)), true
	default:
		return "", false
	}
}

// CavemanPrompt returns an output-compression system instruction for the
// configured caveman level, keeping code, file paths, and diagnostics verbatim.
func CavemanPrompt(level string) string {
	norm, ok := NormalizeCaveman(level)
	if !ok || norm == CavemanOff {
		return ""
	}
	switch norm {
	case CavemanLite:
		return `# OUTPUT STYLE: CAVEMAN-LITE (token-saving prose)
- Drop pleasantries, greetings, question restatements, and generic sign-offs.
- Keep technical prose short, direct, and to the point.
- MUST keep code, file paths, commands, error logs, and protocol markers (STATUS: READY, # SPEC, # PLAN, VERDICT:) 100% verbatim.`
	case CavemanUltra:
		return `# OUTPUT STYLE: CAVEMAN-ULTRA (maximum compression)
- Use only terse bullets, symbols (` + "`->`" + `, ` + "`+`" + `, ` + "`-`" + `), and telegraphic fragments. Zero filler, zero intro, zero outro.
- MUST keep code, file paths, commands, error logs, and protocol markers (STATUS: READY, # SPEC, # PLAN, VERDICT:) 100% verbatim.`
	default: // full
		return `# OUTPUT STYLE: CAVEMAN-FULL (why use many token when few do trick)
- Strip filler, pleasantries, redundant connectors, and explanations already obvious from code.
- Use ultra-short, sharp fragments per point (~60% fewer output tokens).
- MUST keep code, diffs, file paths, commands, error logs, and protocol markers (STATUS: READY, # SPEC, # PLAN, VERDICT:) 100% verbatim.`
	}
}

// CompressOutput applies RTK-style structural compression to noisy CLI output
// (ANSI stripping, passing-test collapsing, duplicate-line dedup) before it
// enters the LLM context window. Failures, errors, and stack traces are kept.
func CompressOutput(cmd, raw string) (compressed string, savedBytes int) {
	if raw == "" {
		return "", 0
	}
	origLen := len(raw)
	clean := raw
	if strings.IndexByte(clean, '\x1b') >= 0 {
		clean = ansiEscapeRe.ReplaceAllString(clean, "")
	}

	var body strings.Builder
	passCollapsed := 0
	lastLine := ""
	dupCount := 0
	blankRun := 0
	hasContent := false

	writeLine := func(s string) {
		if hasContent {
			body.WriteByte('\n')
		}
		body.WriteString(s)
		hasContent = true
	}

	flushDup := func() {
		if dupCount > 0 {
			writeLine(fmt.Sprintf("  [repeated ×%d]", dupCount+1))
			dupCount = 0
		}
	}

	isTestCmd := looksLikeTestCmd(cmd)
	for ln := range strings.SplitSeq(clean, "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		// Keep only final carriage-return segment (collapses progress bar spam).
		if idx := strings.LastIndexByte(ln, '\r'); idx >= 0 {
			ln = ln[idx+1:]
		}
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			blankRun++
			if blankRun <= 1 && hasContent {
				flushDup()
				writeLine("")
				lastLine = ""
			}
			continue
		}
		blankRun = 0

		if isPassingNoiseLine(trimmed, isTestCmd) {
			passCollapsed++
			continue
		}

		if ln == lastLine && trimmed != "" {
			dupCount++
			continue
		}
		flushDup()
		writeLine(ln)
		lastLine = ln
	}
	flushDup()

	bodyStr := strings.TrimSpace(body.String())
	var out string
	if passCollapsed > 0 {
		var b strings.Builder
		b.Grow(len(bodyStr) + 64)
		fmt.Fprintf(&b, "[rtk-compress: %d passing/boilerplate lines collapsed]\n", passCollapsed)
		b.WriteString(bodyStr)
		out = strings.TrimSpace(b.String())
	} else {
		out = bodyStr
	}
	if out == "" {
		out = strings.TrimSpace(strings.ReplaceAll(clean, "\r\n", "\n"))
	}
	saved := max(0, origLen-len(out))
	return out, saved
}

func looksLikeTestCmd(cmd string) bool {
	low := strings.ToLower(cmd)
	for _, kw := range []string{"test", "pytest", "vitest", "jest", "phpunit", "cargo", "rspec", "check"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isPassingNoiseLine(trimmed string, isTestCmd bool) bool {
	low := strings.ToLower(trimmed)
	if strings.Contains(low, "fail") || strings.Contains(low, "error") || strings.Contains(low, "panic") {
		return false
	}
	if goPassLineRe.MatchString(trimmed) || jsPassLineRe.MatchString(trimmed) {
		return true
	}
	if isTestCmd && strings.HasPrefix(trimmed, "passed") && !strings.Contains(low, "0 passed") {
		return true
	}
	return false
}

// SetCaveman updates the Caveman output compression level and persists config.
func (e *Engine) SetCaveman(level string) error {
	norm, ok := NormalizeCaveman(level)
	if !ok {
		return fmt.Errorf("invalid caveman level %q (use: off|lite|full|ultra)", level)
	}
	e.mu.Lock()
	e.cfg.Caveman = norm
	cfg := e.cfg
	e.mu.Unlock()
	e.emitStatus()
	return SaveConfig(cfg)
}

// SetTokenCompress toggles RTK-style input/output compression and persists config.
func (e *Engine) SetTokenCompress(on bool) error {
	e.mu.Lock()
	e.cfg.TokenCompress = on
	cfg := e.cfg
	e.mu.Unlock()
	e.emitStatus()
	return SaveConfig(cfg)
}

// SetEffort updates the `agy --effort` reasoning level and persists config.
func (e *Engine) SetEffort(level string) error {
	norm, ok := NormalizeEffort(level)
	if !ok {
		return fmt.Errorf("invalid effort level %q (use: auto|low|medium|high|xhigh|max)", level)
	}
	e.mu.Lock()
	e.cfg.Effort = norm
	cfg := e.cfg
	e.mu.Unlock()
	e.emitStatus()
	return SaveConfig(cfg)
}

// SetEconomyMode toggles economy mode (fast model for interview/spec/ask/iter-1;
// planner & reviewer stay on HeavyModel) and persists config.
func (e *Engine) SetEconomyMode(on bool) error {
	e.mu.Lock()
	e.cfg.EconomyMode = on
	cfg := e.cfg
	e.mu.Unlock()
	e.emitStatus()
	return SaveConfig(cfg)
}

// SetMaxSessionTokens sets the per-session token budget cap (0 = unlimited)
// and persists config.
func (e *Engine) SetMaxSessionTokens(tokens int) error {
	if tokens < 0 {
		return fmt.Errorf("invalid max session tokens %d (must be >= 0)", tokens)
	}
	e.mu.Lock()
	e.cfg.MaxSessionTokens = tokens
	cfg := e.cfg
	e.mu.Unlock()
	e.emitStatus()
	return SaveConfig(cfg)
}

// ModelHasEffortSuffix reports whether a model ID already encodes an effort
// tier in its name (e.g. gemini-4-neon-high, gemini-4-carbon-medium). Passing
// `--effort` alongside such a model causes `agy` to reject the invocation.
func ModelHasEffortSuffix(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	for _, suf := range []string{"-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	return false
}

// EffectiveEffort computes the dynamic `--effort` value per role/phase when
// cfg.Effort is empty ("auto"). An explicit user override in cfg.Effort is
// always respected verbatim.
func EffectiveEffort(cfg Config, role prompts.Role, isFast bool, fastFails int, isEscalated bool) string {
	if explicit := strings.TrimSpace(cfg.Effort); explicit != "" {
		return explicit
	}
	switch role {
	case prompts.Interviewer, prompts.GoalInterviewer, prompts.SpecRequest:
		if cfg.EconomyMode {
			return "low"
		}
		return "medium"
	case prompts.Planner, prompts.Reviewer:
		return "high"
	case prompts.Coder:
		if isFast && !isEscalated {
			if fastFails == 1 {
				return "medium"
			}
			return "low"
		}
		return "high"
	case prompts.Quick:
		if cfg.EconomyMode {
			return "low"
		}
		return "medium"
	default:
		return "medium"
	}
}

var lockfileNames = map[string]bool{
	"go.sum":              true,
	"package-lock.json":   true,
	"yarn.lock":           true,
	"pnpm-lock.yaml":      true,
	"cargo.lock":          true,
	"composer.lock":       true,
	"gemfile.lock":        true,
	"poetry.lock":         true,
	"uv.lock":             true,
	"pipfile.lock":        true,
	"bun.lock":            true,
	"bun.lockb":           true,
	"flake.lock":          true,
	"npm-shrinkwrap.json": true,
	"packages.lock.json":  true,
	"paket.lock":          true,
	"podfile.lock":        true,
	"pubspec.lock":        true,
}

func isLockOrGeneratedPath(p string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(p, "\\", "/")))
	if lockfileNames[base] {
		return true
	}
	for _, suf := range []string{".min.js", ".min.css", ".pb.go", "_gen.go", ".snap", ".map", ".svg"} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return strings.Contains(base, ".generated.") || strings.Contains(base, "_generated.")
}

func parseDiffGitPath(header string) string {
	if idx := strings.LastIndex(header, ` "b/`); idx >= 0 {
		return strings.Trim(header[idx+4:], `"`)
	}
	if idx := strings.LastIndex(header, " b/"); idx >= 0 {
		return strings.TrimSpace(header[idx+3:])
	}
	fields := strings.Fields(header)
	if len(fields) == 0 {
		return ""
	}
	last := strings.Trim(fields[len(fields)-1], `"`)
	last = strings.TrimPrefix(last, "b/")
	last = strings.TrimPrefix(last, "a/")
	return last
}

// CompressDiff collapses noisy lockfile, generated/minified, and binary diff
// blocks into 1-line stubs while keeping all regular source code hunks intact.
func CompressDiff(raw string) (compressed string, savedBytes int) {
	if raw == "" || !strings.Contains(raw, "diff --git ") {
		return raw, 0
	}
	origLen := len(raw)

	var out strings.Builder
	out.Grow(len(raw))
	wroteLine := false
	writeOut := func(s string) {
		if wroteLine {
			out.WriteByte('\n')
		}
		out.WriteString(s)
		wroteLine = true
	}

	var block []string
	compressedAny := false

	flushBlock := func() {
		if len(block) == 0 {
			return
		}
		header := block[0]
		if !strings.HasPrefix(header, "diff --git ") {
			for _, ln := range block {
				writeOut(ln)
			}
			block = block[:0]
			return
		}
		filePath := parseDiffGitPath(header)
		isBinary := false
		for _, ln := range block[1:] {
			if (strings.HasPrefix(ln, "Binary files ") && strings.HasSuffix(ln, " differ")) || ln == "GIT binary patch" {
				isBinary = true
				break
			}
		}
		if isBinary || isLockOrGeneratedPath(filePath) {
			compressedAny = true
			if isBinary {
				writeOut(fmt.Sprintf("[diff-compressed: %s (binary file omitted)]", filePath))
			} else {
				adds, dels := 0, 0
				for _, ln := range block[1:] {
					if strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++") {
						adds++
					} else if strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---") {
						dels++
					}
				}
				writeOut(fmt.Sprintf("[diff-compressed: %s (+%d/-%d lines, lockfile/generated omitted)]", filePath, adds, dels))
			}
		} else {
			for _, ln := range block {
				writeOut(ln)
			}
		}
		block = block[:0]
	}

	for ln := range strings.SplitSeq(raw, "\n") {
		ln = strings.TrimSuffix(ln, "\r")
		if strings.HasPrefix(ln, "diff --git ") {
			flushBlock()
		}
		block = append(block, ln)
	}
	flushBlock()

	if !compressedAny {
		return raw, 0
	}
	res := out.String()
	saved := max(0, origLen-len(res))
	return res, saved
}

func (e *Engine) compressDiffIfEnabled(raw string) string {
	if !e.Config().TokenCompress || raw == "" {
		return raw
	}
	out, saved := CompressDiff(raw)
	if saved > 0 {
		e.recordRTKSavings(saved)
	}
	return out
}

func (e *Engine) compressIfEnabled(cmd, raw string) string {
	if !e.Config().TokenCompress {
		return raw
	}
	out, saved := CompressOutput(cmd, raw)
	if saved > 0 {
		e.recordRTKSavings(saved)
	}
	return out
}

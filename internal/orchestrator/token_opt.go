package orchestrator

import (
	"fmt"
	"regexp"
	"strings"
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
		return `# OUTPUT STYLE: CAVEMAN-LITE (hemat token output)
- Hapus basa-basi, salam pembuka, pengulangan pertanyaan, dan kalimat penutup generik.
- Tulis prosa teknis sepadat mungkin (kalimat pendek, langsung ke inti).
- WAJIB pertahankan kode, path file, command, error log, dan marker protokol (seperti STATUS: READY, # SPEC, # PLAN, VERDICT:) 100% utuh.`
	case CavemanUltra:
		return `# OUTPUT STYLE: CAVEMAN-ULTRA (kompresi ekstrem)
- Gunakan hanya bullet singkat, simbol (` + "`->`" + `, ` + "`+`" + `, ` + "`-`" + `), dan fragmen telegrap. Nol filler, nol pengantar, nol penutup.
- WAJIB pertahankan kode, path file, command, error log, dan marker protokol (seperti STATUS: READY, # SPEC, # PLAN, VERDICT:) 100% utuh.`
	default: // full
		return `# OUTPUT STYLE: CAVEMAN-FULL (why use many token when few do trick)
- Buang filler, kata sambung berlebihan, basa-basi, dan penjelasan ulang yang sudah jelas dari kode.
- Gunakan kalimat super singkat & tajam per poin (hemat ~60% output token).
- WAJIB pertahankan kode, diff, path file, command, error log, dan marker protokol (seperti STATUS: READY, # SPEC, # PLAN, VERDICT:) 100% utuh.`
	}
}

// CompressOutput applies RTK-style structural compression to noisy CLI output
// (ANSI stripping, passing-test collapsing, duplicate-line dedup) before it
// enters the LLM context window. Failures, errors, and stack traces are kept.
func CompressOutput(cmd, raw string) (compressed string, savedBytes int) {
	if raw == "" {
		return "", 0
	}
	clean := ansiEscapeRe.ReplaceAllString(raw, "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")

	rawLines := strings.Split(clean, "\n")
	var kept []string
	passCollapsed := 0
	lastLine := ""
	dupCount := 0
	blankRun := 0

	flushDup := func() {
		if dupCount > 0 {
			kept = append(kept, fmt.Sprintf("  [repeated ×%d]", dupCount+1))
			dupCount = 0
		}
	}

	isTestCmd := looksLikeTestCmd(cmd)
	for _, ln := range rawLines {
		// Keep only final carriage-return segment (collapses progress bar spam).
		if idx := strings.LastIndexByte(ln, '\r'); idx >= 0 {
			ln = ln[idx+1:]
		}
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			blankRun++
			if blankRun <= 1 && len(kept) > 0 {
				flushDup()
				kept = append(kept, "")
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
		kept = append(kept, ln)
		lastLine = ln
	}
	flushDup()

	var b strings.Builder
	if passCollapsed > 0 {
		fmt.Fprintf(&b, "[rtk-compress: %d passing/boilerplate lines collapsed]\n", passCollapsed)
	}
	b.WriteString(strings.TrimSpace(strings.Join(kept, "\n")))
	out := strings.TrimSpace(b.String())
	if out == "" {
		out = strings.TrimSpace(clean)
	}
	saved := max(0, len(raw)-len(out))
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
		return fmt.Errorf("level caveman tidak valid %q (gunakan: off|lite|full|ultra)", level)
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
		return fmt.Errorf("level effort tidak valid %q (gunakan: auto|low|medium|high|xhigh|max)", level)
	}
	e.mu.Lock()
	e.cfg.Effort = norm
	cfg := e.cfg
	e.mu.Unlock()
	e.emitStatus()
	return SaveConfig(cfg)
}

func (e *Engine) compressIfEnabled(cmd, raw string) string {
	if !e.Config().TokenCompress {
		return raw
	}
	out, saved := CompressOutput(cmd, raw)
	if saved > 0 {
		e.mu.Lock()
		e.savedBytes += saved
		e.mu.Unlock()
	}
	return out
}

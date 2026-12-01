package ui

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

const maxHistoryEntries = 1000

type historyEntry struct {
	Prompt string    `json:"prompt"`
	At     time.Time `json:"at"`
}

// loadHistory reads up to maxHistoryEntries prompts from history.jsonl.
func loadHistory(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []string
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		ln, err := br.ReadBytes('\n')
		if len(ln) > 0 {
			var e historyEntry
			if jerr := json.Unmarshal(ln, &e); jerr == nil && strings.TrimSpace(e.Prompt) != "" {
				if len(out) == 0 || out[len(out)-1] != e.Prompt {
					out = append(out, e.Prompt)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
	}
	if len(out) > maxHistoryEntries {
		out = out[len(out)-maxHistoryEntries:]
	}
	return out
}

func appendHistoryFile(path, prompt string) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// When file exceeds maxHistoryEntries, rewrite compactly atomically;
	// otherwise append atomically via O_APPEND.
	existing := loadHistory(path)
	if len(existing) > 0 && existing[len(existing)-1] == prompt {
		return nil
	}
	if len(existing) >= maxHistoryEntries {
		trimmed := append(existing[len(existing)-(maxHistoryEntries-1):], prompt)
		var b strings.Builder
		now := time.Now()
		for _, p := range trimmed {
			line, _ := json.Marshal(historyEntry{Prompt: p, At: now})
			b.Write(line)
			b.WriteByte('\n')
		}
		return writeAtomicBytes(path, []byte(b.String()))
	}
	line, err := json.Marshal(historyEntry{Prompt: prompt, At: time.Now()})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func writeAtomicBytes(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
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
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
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

type historySearch struct {
	active  bool
	query   string
	matches []string
	cursor  int
}

func (m *Model) openHistorySearch() {
	if len(m.history) == 0 {
		m.addInfo(orchestrator.LInfo, "Prompt history is empty.")
		return
	}
	m.histSearch = historySearch{active: true, query: ""}
	m.refreshHistoryMatches()
}

func (m *Model) refreshHistoryMatches() {
	q := strings.ToLower(strings.TrimSpace(m.histSearch.query))
	var matches []string
	// Newest first
	for i := len(m.history) - 1; i >= 0; i-- {
		p := m.history[i]
		if q == "" || fuzzySubseqMatch(strings.ToLower(p), q) {
			matches = append(matches, p)
			if len(matches) >= 50 {
				break
			}
		}
	}
	m.histSearch.matches = matches
	if m.histSearch.cursor >= len(matches) {
		m.histSearch.cursor = 0
	}
}

func fuzzySubseqMatch(haystack, needle string) bool {
	if strings.Contains(haystack, needle) {
		return true
	}
	qi := 0
	qr := []rune(needle)
	for _, r := range haystack {
		if qi < len(qr) && r == qr[qi] {
			qi++
		}
	}
	return qi == len(qr)
}

func (m *Model) handleHistorySearchKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if !m.histSearch.active {
		return nil, false
	}
	switch k.String() {
	case "esc", "ctrl+c", "ctrl+r":
		m.histSearch.active = false
		return nil, true
	case "up", "ctrl+p":
		if m.histSearch.cursor > 0 {
			m.histSearch.cursor--
		}
		return nil, true
	case "down", "ctrl+n":
		if m.histSearch.cursor < len(m.histSearch.matches)-1 {
			m.histSearch.cursor++
		}
		return nil, true
	case "enter", "tab":
		if len(m.histSearch.matches) > 0 {
			chosen := m.histSearch.matches[m.histSearch.cursor]
			m.ta.SetValue(chosen)
			m.ta.CursorEnd()
		}
		m.histSearch.active = false
		return nil, true
	case "backspace":
		r := []rune(m.histSearch.query)
		if len(r) > 0 {
			m.histSearch.query = string(r[:len(r)-1])
			m.refreshHistoryMatches()
		}
		return nil, true
	default:
		if k.Type == tea.KeyRunes {
			m.histSearch.query += string(k.Runes)
			m.refreshHistoryMatches()
			return nil, true
		}
		if k.Type == tea.KeySpace {
			m.histSearch.query += " "
			m.refreshHistoryMatches()
			return nil, true
		}
	}
	return nil, true
}

func (m *Model) renderHistorySearch(w int) string {
	if !m.histSearch.active {
		return ""
	}
	var b strings.Builder
	b.WriteString(sSel.Render("Ctrl+R Reverse History Search: "))
	b.WriteString(sBold.Render(m.histSearch.query + "▍"))
	b.WriteString(sDim.Render("   ↑/↓ select · Enter/Tab use · Esc close"))
	b.WriteByte('\n')
	if len(m.histSearch.matches) == 0 {
		b.WriteString(sDim.Render("  (no matching history entries)"))
	} else {
		const maxRows = 7
		start := 0
		if m.histSearch.cursor >= maxRows {
			start = m.histSearch.cursor - maxRows + 1
		}
		end := min(len(m.histSearch.matches), start+maxRows)
		for i := start; i < end; i++ {
			line := truncStr(oneLine(m.histSearch.matches[i]), max(10, w-8))
			if i == m.histSearch.cursor {
				b.WriteString(sSel.Render("❯ " + line))
			} else {
				b.WriteString(sDim.Render("  " + line))
			}
			b.WriteByte('\n')
		}
	}
	return sPicker.Width(max(10, w)).Render(strings.TrimRight(b.String(), "\n"))
}

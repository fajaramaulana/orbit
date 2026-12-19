package ui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/updater"
	"github.com/fajaramaulana/orbit/internal/verifier"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func newTestModel(t *testing.T) *Model {
	t.Helper()
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	cfg := orchestrator.DefaultConfig()
	eng := orchestrator.New(t.TempDir(), cfg)
	t.Cleanup(eng.Shutdown)

	m := New(eng, "0.2.0-test", "dark")
	m.termOut = io.Discard
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return m
}

func TestIdleScreenView(t *testing.T) {
	m := newTestModel(t)
	v := m.View()

	for _, want := range []string{
		"orbit",
		"IDLE", "DISCOVERY", "PLAN", "CODE", "VERIFY", "REVIEW",
		"Stream", "Plan", "Diff",
		"iter 0/5",
		"/done", "/quick", "/diff", "/plan", "/verify", "/resume", "/model", "/new", "/quit",
	} {
		if !strings.Contains(v, want) {
			t.Errorf("idle view missing %q", want)
		}
	}
}

func TestTabCyclingAndSlashCommands(t *testing.T) {
	m := newTestModel(t)
	if m.tab != tabStream {
		t.Fatalf("expected tabStream, got %d", m.tab)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.tab != tabPlan {
		t.Fatalf("expected tabPlan after Tab, got %d", m.tab)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.tab != tabDiff {
		t.Fatalf("expected tabDiff after second Tab, got %d", m.tab)
	}

	// /plan and /diff slash commands
	m.runCommand("/plan")
	if m.tab != tabPlan {
		t.Fatalf("expected tabPlan after /plan, got %d", m.tab)
	}
	m.runCommand("/help")
	if m.tab != tabStream {
		t.Fatalf("expected tabStream after /help, got %d", m.tab)
	}

	// /model inline update
	m.runCommand("/model claude-opus-5-5-high gemini-3.8-flash-low")
	cfg := m.eng.Config()
	if cfg.HeavyModel != "claude-opus-5-5-high" || cfg.FastModel != "gemini-3.8-flash-low" {
		t.Fatalf("unexpected models after /model: %+v", cfg)
	}
}

func TestStreamingAndApprovalGateUI(t *testing.T) {
	m := newTestModel(t)

	m.handleEngine(orchestrator.PhaseMsg{Phase: orchestrator.PhaseCode, Title: "Fase 3 · CODE"})
	m.handleEngine(orchestrator.AgentStartMsg{Role: prompts.Coder, Model: "gemini-4-neon-high"})
	m.handleEngine(orchestrator.AgentEventMsg{
		Role: prompts.Coder,
		Ev: runner.Event{
			Kind:      runner.KindToolStart,
			StepIndex: 1,
			Tool:      &runner.ToolCall{Name: "run_command", Params: map[string]any{"CommandLine": "go test ./..."}},
		},
	})
	m.handleEngine(orchestrator.AgentEventMsg{
		Role: prompts.Coder,
		Ev: runner.Event{
			Kind:      runner.KindToolEnd,
			StepIndex: 1,
			Tool:      &runner.ToolCall{Name: "run_command", Params: map[string]any{"CommandLine": "go test ./..."}, Duration: 1.2},
		},
	})
	m.handleEngine(orchestrator.AgentEventMsg{
		Role: prompts.Coder,
		Ev:   runner.Event{Kind: runner.KindText, Text: "Implementasi selesai."},
	})
	m.handleEngine(orchestrator.DocsMsg{Spec: "# SPEC\nTujuan", Plan: "# PLAN\nLangkah 1"})
	m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitApproval})

	if m.mode != modeApproval {
		t.Fatalf("expected modeApproval, got %v", m.mode)
	}
	v := m.View()
	if !strings.Contains(v, "Approve & Start Auto-Loop") || !strings.Contains(v, "Revise Plan") {
		t.Fatalf("approval bar not rendered:\n%s", v)
	}

	// Pressing 'r' enters revise mode
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if m.mode != modeRevise {
		t.Fatalf("expected modeRevise after 'r', got %v", m.mode)
	}
	// Esc returns to approval mode
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.mode != modeApproval {
		t.Fatalf("expected modeApproval after Esc, got %v", m.mode)
	}
}

func TestAtFileFuzzyAutocomplete(t *testing.T) {
	m := newTestModel(t)
	m.repoFiles = []string{"cmd/orbit/main.go", "internal/ui/model.go", "internal/orchestrator/flow.go"}
	m.repoFilesAt = time.Now()

	m.ta.SetValue("cek @flw")
	m.ta.CursorEnd()
	m.updateAtPopup()

	if !m.at.active || len(m.at.matches) == 0 {
		t.Fatalf("expected @file popup active, got active=%v matches=%v", m.at.active, m.at.matches)
	}
	if m.at.matches[0] != "internal/orchestrator/flow.go" {
		t.Fatalf("unexpected top match: %v", m.at.matches)
	}
	v := m.View()
	if !strings.Contains(v, "@file") || !strings.Contains(v, "internal/orchestrator/flow.go") {
		t.Fatalf("popup not rendered in view:\n%s", v)
	}

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.at.active {
		t.Fatal("popup should close after Tab accept")
	}
	if !strings.Contains(m.ta.Value(), "@internal/orchestrator/flow.go") {
		t.Fatalf("unexpected textarea value: %q", m.ta.Value())
	}
}

func TestSteeringQueueStatus(t *testing.T) {
	m := newTestModel(t)
	m.eng.EnqueueSteering("jangan ubah API publik")
	m.handleEngine(orchestrator.StatusMsg{Snap: m.eng.Snapshot()})
	v := m.View()
	if !strings.Contains(v, "queue 1") {
		t.Fatalf("expected steering queue indicator in status bar:\n%s", v)
	}
}

func TestCollapsibleToolAndVerifyBlocks(t *testing.T) {
	m := newTestModel(t)
	m.handleEngine(orchestrator.AgentEventMsg{
		Role: prompts.Coder,
		Ev: runner.Event{
			Kind:      runner.KindToolEnd,
			StepIndex: 1,
			Tool:      &runner.ToolCall{Name: "read_file", Output: "DETAIL_BARIS_1\nDETAIL_BARIS_2", Duration: 0.4},
		},
	})
	vCollapsed := m.View()
	if strings.Contains(vCollapsed, "DETAIL_BARIS_1") {
		t.Fatalf("expected tool output collapsed initially:\n%s", vCollapsed)
	}

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	if !m.expandTools {
		t.Fatal("expected expandTools=true after Ctrl+O")
	}
	vExpanded := m.View()
	if !strings.Contains(vExpanded, "DETAIL_BARIS_1") || !strings.Contains(vExpanded, "Ctrl+O collapse") {
		t.Fatalf("expected expanded tool output after Ctrl+O:\n%s", vExpanded)
	}
}

func TestStructuredDiscoveryWidget(t *testing.T) {
	m := newTestModel(t)
	m.handleEngine(orchestrator.AgentEventMsg{
		Role: prompts.Interviewer,
		Ev: runner.Event{
			Kind:     runner.KindResult,
			Status:   "SUCCESS",
			Response: "1. Format output? *Default: JSON*\n2. Timeout? *Default: 30s*\n",
		},
	})
	m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitDiscovery, Hint: "jawab"})
	if len(m.discOpts) == 0 {
		t.Fatal("expected structured discovery options parsed")
	}
	v := m.View()
	if !strings.Contains(v, "Quick Discovery Choices") || !strings.Contains(v, "Use all suggested defaults") {
		t.Fatalf("discovery widget not rendered:\n%s", v)
	}

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.discCursor != 0 {
		t.Fatalf("expected discCursor=0 after Down, got %d", m.discCursor)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.discCursor != 1 {
		t.Fatalf("expected discCursor=1 after second Down, got %d", m.discCursor)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if m.discCursor != 0 {
		t.Fatalf("expected discCursor=0 after Up, got %d", m.discCursor)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if !strings.Contains(m.ta.Value(), "JSON") {
		t.Fatalf("expected Tab to populate textarea with option value, got %q", m.ta.Value())
	}
}

func TestParseDiscoveryOptionsMultilineAndFallback(t *testing.T) {
	multiline := strings.Join([]string{
		"1. **Format output**: Format apa yang diinginkan?",
		"   *Default: JSON*",
		"2. **Timeout**: Berapa lama batas tunggu?",
		"   - **Rekomendasi:** 30s (dengan retry)",
		"3. **Logging**: Level log standar?",
		"   > _Default: info_level_",
		"4. **Mode cache**:",
		"   *(Rekomendasi: in-memory)*",
	}, "\n")

	opts := parseDiscoveryOptions(multiline)
	if len(opts) < 5 {
		t.Fatalf("expected 5 options (all-defaults + 4 defaults), got %d: %+v", len(opts), opts)
	}
	for _, want := range []string{
		"1. Default: JSON",
		"2. Rekomendasi: 30s (dengan retry)",
		"3. Default: info_level",
		"4. Rekomendasi: in-memory",
	} {
		if !strings.Contains(opts[0].value, want) {
			t.Errorf("opts[0].value missing %q; got %q", want, opts[0].value)
		}
	}
	if strings.Contains(opts[0].value, "Format output") {
		t.Errorf("bold heading mistakenly extracted as default: %q", opts[0].value)
	}

	// Inline italic emphasis in question text must not suppress an explicit next-line Default:.
	inlineEmphasis := "1. Apakah *API* ini butuh autentikasi?\n   _Default:_ Ya, JWT\n"
	emOpts := parseDiscoveryOptions(inlineEmphasis)
	if len(emOpts) < 1 || !strings.Contains(emOpts[0].value, "1. Default: Ya, JWT") {
		t.Fatalf("expected explicit next-line Default to override inline italic emphasis, got %+v", emOpts)
	}

	// Numbered questions without any extractable default must fall back to non-empty option [1].
	noDefaults := "1. **Target pengguna** aplikasi ini?\n2. **Batas scope** yang tidak boleh diubah?\n"
	fbOpts := parseDiscoveryOptions(noDefaults)
	if len(fbOpts) != 1 {
		t.Fatalf("expected 1 fallback option, got %d: %+v", len(fbOpts), fbOpts)
	}
	if fbOpts[0].value != "Use all suggested defaults" {
		t.Fatalf("expected fallback value %q, got %q", "Use all suggested defaults", fbOpts[0].value)
	}
	if !strings.Contains(fbOpts[0].label, "Use all suggested defaults") {
		t.Fatalf("expected fallback label to contain default text, got %q", fbOpts[0].label)
	}
}

func TestDiscoveryKeyEnterPriorityAndEmptyFallback(t *testing.T) {
	lastUserBlock := func(m *Model) string {
		for i := len(m.blocks) - 1; i >= 0; i-- {
			if m.blocks[i].kind == bkUser {
				return m.blocks[i].text
			}
		}
		return ""
	}

	t.Run("prompt text /done takes priority over active discovery widget cursor", func(t *testing.T) {
		m := newTestModel(t)
		m.handleEngine(orchestrator.AgentEventMsg{
			Role: prompts.Interviewer,
			Ev: runner.Event{
				Kind:     runner.KindResult,
				Status:   "SUCCESS",
				Response: "1. Format output?\n   Default: JSON\n",
			},
		})
		m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitDiscovery})

		// Select first discovery item, then type /done into prompt box.
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
		if m.discCursor != 0 {
			t.Fatalf("expected discCursor=0, got %d", m.discCursor)
		}
		m.ta.SetValue("/done")
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})

		if m.ta.Value() != "" {
			t.Fatalf("expected prompt cleared after Enter, got %q", m.ta.Value())
		}
		if m.discCursor != -1 {
			t.Fatalf("expected discCursor reset to -1, got %d", m.discCursor)
		}
		if got := lastUserBlock(m); got != "/done" {
			t.Fatalf("expected /done submitted instead of widget option, got %q", got)
		}
	})

	t.Run("manual prompt answer takes priority over discovery widget cursor", func(t *testing.T) {
		m := newTestModel(t)
		m.handleEngine(orchestrator.AgentEventMsg{
			Role: prompts.Interviewer,
			Ev: runner.Event{
				Kind:     runner.KindResult,
				Status:   "SUCCESS",
				Response: "1. Format output?\n   Rekomendasi: JSON\n",
			},
		})
		m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitDiscovery})

		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
		m.ta.SetValue("pakai YAML saja")
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})

		if got := lastUserBlock(m); got != "pakai YAML saja" {
			t.Fatalf("expected manual answer submitted, got %q", got)
		}
		if m.discCursor != -1 {
			t.Fatalf("expected discCursor reset to -1, got %d", m.discCursor)
		}
	})

	t.Run("enter on widget option with empty value falls back instead of silent no-op", func(t *testing.T) {
		m := newTestModel(t)
		m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitDiscovery})
		m.discOpts = []pickItem{
			{label: "", value: "   "},
			{label: "✓ Pakai konfigurasi standar", value: ""},
		}

		// First item: both value and label empty -> falls back to defaultDiscoveryFallback.
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if got := lastUserBlock(m); got != "Use all suggested defaults" {
			t.Fatalf("expected non-empty fallback submitted on empty widget option, got %q", got)
		}

		// Second item: empty value falls back to cleaned label.
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if got := lastUserBlock(m); got != "Pakai konfigurasi standar" {
			t.Fatalf("expected label fallback submitted, got %q", got)
		}
	})
}

func TestTinyTerminalResizeDoesNotPanic(t *testing.T) {
	m := newTestModel(t)
	m.handleEngine(orchestrator.AgentEventMsg{
		Role: prompts.Coder,
		Ev: runner.Event{
			Kind:      runner.KindToolEnd,
			StepIndex: 1,
			Tool:      &runner.ToolCall{Name: "run_command", Failed: true, Output: "err1\nerr2\nerr3\nerr4\nerr5"},
		},
	})
	m.diff = "diff --git a/f.go b/f.go\n+" + strings.Repeat("é", 40) + "\n"
	m.diffStat = " f.go | 1 +"
	m.repoFiles = []string{"very/long/path/to/file.go"}
	m.repoFilesAt = time.Now()
	m.ta.SetValue("@file")
	m.ta.CursorEnd()
	m.updateAtPopup()

	for _, sz := range [][2]int{{1, 1}, {4, 3}, {10, 6}, {25, 10}} {
		_, _ = m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		for tab := tabStream; tab <= tabDiff; tab++ {
			m.switchTab(tab)
			if out := m.View(); out == "" {
				t.Fatalf("empty view at %dx%d tab=%d", sz[0], sz[1], tab)
			}
		}
	}
}

func TestSlashPopupAndRegistry(t *testing.T) {
	m := newTestModel(t)

	// Write a custom command and reload registry.
	cmdDir := orchestrator.CommandsDir()
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "audit.md"), []byte("---\ndescription: Custom audit flow\nmode: ASK\n---\nAudit $ARGUMENTS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.runCommand("/reload")

	cmds := m.AllCommands()
	foundAudit := false
	for _, c := range cmds {
		if c.Name == "/audit" && c.Category == "Custom" {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("expected /audit custom command in registry after /reload")
	}

	// Fuzzy filter should match exact/prefix/subseq and aliases.
	if matches := filterCommands(cmds, "aud"); len(matches) == 0 || matches[0].Name != "/audit" {
		t.Fatalf("expected /audit first for 'aud', got %+v", matches)
	}
	if matches := filterCommands(cmds, "exit"); len(matches) == 0 || matches[0].Name != "/quit" {
		t.Fatalf("expected /quit alias match for 'exit', got %+v", matches)
	}

	// Typing "/" opens slash popup; Tab completes, Enter executes /status.
	m.ta.SetValue("/statu")
	m.ta.CursorEnd()
	m.updateSlashPopup()
	if !m.slash.active || len(m.slash.matches) == 0 || m.slash.matches[0].Name != "/status" {
		t.Fatalf("expected slash popup active on /status, got active=%v matches=%+v", m.slash.active, m.slash.matches)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.slash.active {
		t.Fatal("expected slash popup closed after Enter")
	}
	var joined strings.Builder
	for _, b := range m.blocks {
		joined.WriteString(b.text)
	}
	if !strings.Contains(joined.String(), "Runtime Status") || !strings.Contains(joined.String(), "Status file") {
		t.Fatalf("expected /status markdown block, got:\n%s", joined.String())
	}
}

func TestInlineBashParseAndResult(t *testing.T) {
	if cmd, attach, ok := ParseInlineBash("!go test ./..."); !ok || !attach || cmd != "go test ./..." {
		t.Fatalf("bad ! parse: cmd=%q attach=%v ok=%v", cmd, attach, ok)
	}
	if cmd, attach, ok := ParseInlineBash("!!ls -la"); !ok || attach || cmd != "ls -la" {
		t.Fatalf("bad !! parse: cmd=%q attach=%v ok=%v", cmd, attach, ok)
	}
	if _, _, ok := ParseInlineBash("!!   "); ok {
		t.Fatal("empty !! should not match")
	}
	if _, _, ok := ParseInlineBash("normal prompt"); ok {
		t.Fatal("plain text should not parse as bash")
	}

	m := newTestModel(t)
	m.handleBashInlineResult(bashInlineResultMsg{cmd: "pwd", output: "/repo", exitCode: 0, dur: 5 * time.Millisecond, attach: false})
	if snap := m.eng.Snapshot(); snap.BashCount != 0 {
		t.Fatalf("!! local command should keep BashCount=0, got %d", snap.BashCount)
	}
	m.handleBashInlineResult(bashInlineResultMsg{cmd: "go version", output: "go1.26", exitCode: 0, dur: 5 * time.Millisecond, attach: true})
	m.snap = m.eng.Snapshot()
	if m.snap.BashCount != 1 {
		t.Fatalf("! attached command should increment BashCount=1, got %d", m.snap.BashCount)
	}
	if v := m.View(); !strings.Contains(v, "📎1") {
		t.Fatalf("expected status bar bash attachment badge 📎1:\n%s", v)
	}
}

func TestPersistentHistoryAndCtrlRSearch(t *testing.T) {
	m := newTestModel(t)
	hPath := filepath.Join(t.TempDir(), "history.jsonl")

	// Dedup consecutive duplicates & enforce maxHistoryEntries cap (1000).
	for _, p := range []string{"first prompt", "first prompt", "fix auth middleware", "add telemetry metrics"} {
		if err := appendHistoryFile(hPath, p); err != nil {
			t.Fatal(err)
		}
	}
	got := loadHistory(hPath)
	if len(got) != 3 || got[0] != "first prompt" || got[2] != "add telemetry metrics" {
		t.Fatalf("unexpected loaded history: %+v", got)
	}

	m.history = got
	m.historyPath = hPath

	// Ctrl+R opens reverse fuzzy search; typing filters matches; Enter fills prompt box.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	if !m.histSearch.active || len(m.histSearch.matches) != 3 {
		t.Fatalf("expected Ctrl+R history search active with 3 matches, got active=%v matches=%+v", m.histSearch.active, m.histSearch.matches)
	}
	for _, r := range "auth" {
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if len(m.histSearch.matches) != 1 || m.histSearch.matches[0] != "fix auth middleware" {
		t.Fatalf("expected fuzzy match 'fix auth middleware', got %+v", m.histSearch.matches)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.histSearch.active {
		t.Fatal("expected Ctrl+R modal closed on Enter")
	}
	if m.ta.Value() != "fix auth middleware" {
		t.Fatalf("expected prompt populated from history, got %q", m.ta.Value())
	}
}

func TestModeCyclerAndViewBadge(t *testing.T) {
	m := newTestModel(t)
	if m.snap.ExecMode != orchestrator.ModeLoop {
		t.Fatalf("expected default LOOP, got %s", m.snap.ExecMode)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.snap.ExecMode != orchestrator.ModeDirect {
		t.Fatalf("expected DIRECT after Shift+Tab, got %s", m.snap.ExecMode)
	}
	if v := m.View(); !strings.Contains(v, "DIRECT") {
		t.Fatalf("expected DIRECT badge in header:\n%s", v)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.snap.ExecMode != orchestrator.ModeAsk {
		t.Fatalf("expected ASK after second Shift+Tab, got %s", m.snap.ExecMode)
	}
	if v := m.View(); !strings.Contains(v, "ASK") {
		t.Fatalf("expected ASK badge in header:\n%s", v)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.snap.ExecMode != orchestrator.ModeLoop {
		t.Fatalf("expected wrap back to LOOP, got %s", m.snap.ExecMode)
	}
}

func TestSteerCommandAndFollowUpQueueView(t *testing.T) {
	m := newTestModel(t)

	// /steer without active job reports clear error instead of queuing silently.
	m.runCommand("/steer use stdlib")
	foundErr := false
	for _, b := range m.blocks {
		if strings.Contains(b.text, "no active") || strings.Contains(b.text, "/steer requires") {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatal("expected /steer when idle to report no active process")
	}

	// Follow-up queue count shows up in status bar when queued.
	m.eng.EnqueueSteering("follow up note")
	m.snap = m.eng.Snapshot()
	if m.snap.QueueLen != 1 {
		t.Fatalf("expected QueueLen=1, got %d", m.snap.QueueLen)
	}
	if v := m.View(); !strings.Contains(v, "queue 1") {
		t.Fatalf("expected queue indicator in status bar:\n%s", v)
	}
}

func TestClipboardExtractAndOSC52(t *testing.T) {
	resp := "Berikut contohnya:\n```go\nfmt.Println(1)\n```\nDan hasil:\n```go\nfmt.Println(2)\n```\nSelesai."
	code, kind := ExtractCopyTarget(resp, "")
	if code != "fmt.Println(2)" || kind != "last code block" {
		t.Fatalf("unexpected code extract: kind=%q code=%q", kind, code)
	}
	all, kindAll := ExtractCopyTarget(resp, "all")
	if all != resp || kindAll != "full response" {
		t.Fatalf("unexpected all extract: kind=%q all=%q", kindAll, all)
	}
	plain, kindPlain := ExtractCopyTarget("no code block", "code")
	if plain != "no code block" || kindPlain != "last response" {
		t.Fatalf("unexpected fallback extract: kind=%q plain=%q", kindPlain, plain)
	}

	seqNormal := BuildOSC52("hi", false)
	if !strings.HasPrefix(seqNormal, "\x1b]52;c;aGk=\x07") {
		t.Fatalf("unexpected OSC52: %q", seqNormal)
	}
	seqTmux := BuildOSC52("hi", true)
	if !strings.HasPrefix(seqTmux, "\x1bPtmux;\x1b\x1b]52;c;aGk=\x07\x1b\\") {
		t.Fatalf("unexpected tmux OSC52: %q", seqTmux)
	}

	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	m.lastAgentText = "```txt\nhello\n```"
	m.copyLastResponse("code")
	if !strings.Contains(buf.String(), "52;c;") {
		t.Fatalf("expected OSC52 written to termOut, got %q", buf.String())
	}
}

func TestNotifierTitleOSC9AndTransitions(t *testing.T) {
	repo := orchestrator.RepoInfo{Name: "myrepo"}
	cases := []struct {
		snap orchestrator.Snapshot
		want string
	}{
		{orchestrator.Snapshot{Status: ""}, "orbit [IDLE] myrepo"},
		{orchestrator.Snapshot{Busy: true, Phase: orchestrator.PhaseCode, Job: "loop"}, "orbit [WORKING] myrepo (CODE)"},
		{orchestrator.Snapshot{Await: orchestrator.AwaitApproval, Status: orchestrator.StatusAwaitApprov}, "orbit [WAITING] myrepo (approval)"},
		{orchestrator.Snapshot{Status: orchestrator.StatusPaused, PauseReason: "rate limit exceeded"}, "orbit [PAUSED] myrepo (rate-limit)"},
		{orchestrator.Snapshot{Status: orchestrator.StatusSuccess}, "orbit [DONE] myrepo"},
		{orchestrator.Snapshot{Status: orchestrator.StatusMaxIter}, "orbit [ERROR] myrepo"},
	}
	for _, tc := range cases {
		if got := FormatTerminalTitle(tc.snap, repo); got != tc.want {
			t.Errorf("title got %q want %q", got, tc.want)
		}
	}

	if got := BuildOSC9("Done", false); got != "\a\x1b]9;Done\x07" {
		t.Fatalf("unexpected OSC9: %q", got)
	}
	if got := BuildOSC9("Done", true); got != "\a\x1bPtmux;\x1b\x1b]9;Done\x07\x1b\\" {
		t.Fatalf("unexpected tmux OSC9: %q", got)
	}

	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	t.Setenv("TMUX", "")
	m.notifyTransition("working", "done", orchestrator.Snapshot{Iter: 2})
	if !strings.Contains(buf.String(), "\a\x1b]9;orbit [") || !strings.Contains(buf.String(), "done") {
		t.Fatalf("expected BEL+OSC9 transition notification, got %q", buf.String())
	}
}

func TestContextMeterAndPlanChecklistStrip(t *testing.T) {
	m := newTestModel(t)
	m.snap.SessionID = "s-test"
	m.snap.ContextPct = 72
	m.snap.Phase = orchestrator.PhaseCode
	m.snap.PlanDone = 2
	m.snap.PlanTotal = 5
	m.snap.PlanCurrent = "Implement parser"
	m.layout()

	v := m.View()
	if !strings.Contains(v, "ctx 72%") {
		t.Fatalf("expected context meter in status bar:\n%s", v)
	}
	if !strings.Contains(v, "Plan: 2/5 • Implement parser") {
		t.Fatalf("expected live plan checklist strip:\n%s", v)
	}
}

func TestGuidedGoalWizardFlowAndView(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	cfg := orchestrator.DefaultConfig()
	cfg.AgyBin = "/bin/false"
	eng := orchestrator.New(t.TempDir(), cfg)
	t.Cleanup(eng.Shutdown)

	m := New(eng, "0.2.0-test", "dark")
	m.termOut = io.Discard
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	// /guided-goal with inline objective jumps straight to criteria step (Step 2/5).
	m.runCommand("/guided-goal Refactor login")
	if m.mode != modeGoalWizard || m.goalWiz == nil {
		t.Fatalf("expected modeGoalWizard active, got mode=%d", m.mode)
	}
	if m.goalWiz.step != gwCriteria || m.goalWiz.objective != "Refactor login" {
		t.Fatalf("unexpected wizard init state: %+v", m.goalWiz)
	}
	v := m.View()
	if !strings.Contains(v, "Guided Goal") || !strings.Contains(v, "Step 2/5") {
		t.Fatalf("expected guided goal wizard view:\n%s", v)
	}

	// Step 2: type criteria -> Enter advances to Verify step.
	m.ta.SetValue("Login atomic; Session expiry")
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.goalWiz.step != gwVerify {
		t.Fatalf("expected step gwVerify, got %d", m.goalWiz.step)
	}

	// Step 3: pick second option (Strict scope + auto-detect) -> Enter advances to Budget step.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.goalWiz.step != gwBudget || m.goalWiz.scopeMode != orchestrator.GoalScopeStrict {
		t.Fatalf("expected gwBudget + strict scope, got step=%d scope=%q", m.goalWiz.step, m.goalWiz.scopeMode)
	}

	// Step 4: pick second option (8 iterasi) -> Enter advances to Launch step.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.goalWiz.step != gwLaunch || m.goalWiz.maxIter != 8 {
		t.Fatalf("expected gwLaunch + maxIter=8, got step=%d maxIter=%d", m.goalWiz.step, m.goalWiz.maxIter)
	}

	// Step 5: check summary before launch.
	vLaunch := m.View()
	if !strings.Contains(vLaunch, "Refactor login") || !strings.Contains(vLaunch, "Budget: 8 iter") {
		t.Fatalf("expected summary in step 5 view:\n%s", vLaunch)
	}

	// Press Enter on default option (Guided AI Interview -> PLAN -> Approve) closes wizard.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.mode != modePrompt || m.goalWiz != nil {
		t.Fatalf("expected wizard closed after launch, got mode=%d", m.mode)
	}
	eng.WaitIdle(2 * time.Second)

	// DocsMsg with Goal updates Plan tab, and Snapshot.GoalObjective renders badge in header.
	m.handleEngine(orchestrator.DocsMsg{Goal: "# GOAL\n## Objective\nAmankan auth", Plan: "# PLAN\n1. Step A"})
	m.snap.GoalObjective = "Amankan auth"
	m.switchTab(tabPlan)
	planView := m.vps[tabPlan].View()
	if !strings.Contains(planView, "Objective") || !strings.Contains(planView, "Amankan") || !strings.Contains(planView, "PLAN") {
		t.Fatalf("expected GOAL.md rendered in Plan tab:\n%s", planView)
	}
	if !strings.Contains(m.View(), "Amankan auth") {
		t.Fatalf("expected goal badge in header view:\n%s", m.View())
	}
}

func TestV03BugFixesAndPowerFeatures(t *testing.T) {
	m := newTestModel(t)

	// Bug fix #3: AwaitMsg must NOT clobber open modeGoalWizard.
	m.openGoalWizard("Test wizard safety")
	m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitIdle})
	if m.mode != modeGoalWizard || m.goalWiz == nil {
		t.Fatalf("expected modeGoalWizard preserved after AwaitMsg, got mode=%d", m.mode)
	}
	m.closeGoalWizard()

	// Bug fix #6: Custom command with $ARGUMENTS must have NeedsArgs=true in popup.
	cmdDir := orchestrator.CommandsDir()
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "askrev.md"), []byte("---\ndescription: Review with arg\n---\nCheck $ARGUMENTS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.runCommand("/reload")
	m.ta.SetValue("/askrev")
	m.ta.CursorEnd()
	m.updateSlashPopup()
	if !m.slash.active || len(m.slash.matches) == 0 || !m.slash.matches[0].NeedsArgs {
		t.Fatalf("expected /askrev NeedsArgs=true in slash popup, got %+v", m.slash.matches)
	}

	// Token optimization commands: /caveman, /compress, /effort, /remember.
	m.runCommand("/caveman full")
	m.runCommand("/effort high")
	m.runCommand("/remember jangan pakai global state")
	v := m.View()
	if !strings.Contains(v, "🪨 full") || !strings.Contains(v, "effort:high") {
		t.Fatalf("expected caveman & effort badges in status bar:\n%s", v)
	}

	// Ctrl+F viewport search finds matching lines.
	m.addInfo(orchestrator.LInfo, "UNIQUE_NEEDLE_XYZ")
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlF})
	if !m.vpSearch.active {
		t.Fatal("expected Ctrl+F viewport search active")
	}
	for _, r := range "UNIQUE_NEEDLE" {
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if len(m.vpSearch.lines) == 0 {
		t.Fatal("expected viewport search to find UNIQUE_NEEDLE")
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.vpSearch.active {
		t.Fatal("expected Esc to close viewport search")
	}

	// MCP picker opens cleanly from mcpListMsg.
	m.handleMCPList(mcpListMsg{
		servers: []runner.MCPServer{
			{Name: "fs", Enabled: true, Transport: "stdio", Target: "npx fs"},
		},
	})
	if m.mode != modePicker || m.picker == nil || m.picker.onDelete == nil {
		t.Fatalf("expected MCP picker open with delete handler, got mode=%d", m.mode)
	}
	m.closePicker()

	// Async repoFilesMsg + smart context mentions (@diff, @staged, @verify).
	_, _ = m.Update(repoFilesMsg{files: []string{"internal/ui/model.go"}})
	m.ta.SetValue("@di")
	m.ta.CursorEnd()
	m.updateAtPopup()
	if !m.at.active || len(m.at.matches) == 0 || m.at.matches[0] != "diff" {
		t.Fatalf("expected @diff smart mention match, got active=%v matches=%v", m.at.active, m.at.matches)
	}

	// Live subagent strip & model telemetry render clearly above editor and in footer.
	m.snap.Busy = true
	m.snap.ActiveRole = "coder"
	m.snap.Model = "gemini-4-neon-high"
	m.snap.PinnedCount = 2
	m.snap.Agents = []orchestrator.AgentActivity{
		{
			ID:          "ag-1",
			Name:        "subagent:research",
			Role:        "research",
			Model:       "gemini-3.8-flash-medium",
			Status:      "running",
			CurrentTool: "read_file",
			Task:        "audit auth",
			IsSubagent:  true,
			StartedAt:   time.Now().Add(-3 * time.Second),
		},
	}
	vLive := m.View()
	for _, want := range []string{"subagent:research", "gemini-3.8-flash-medium", "read_file", "🤖 1 sub", "📌2", "coder · gemini-4-neon-high"} {
		if !strings.Contains(vLive, want) {
			t.Fatalf("expected %q in live subagent view:\n%s", want, vLive)
		}
	}

	// Folder, branch, dirty counts, and worktree badge display in powerline footer & welcome card.
	m.repo.Cwd = "/tmp/project/feature-dir"
	m.repo.Branch = "feat/demo"
	m.repo.Staged = 2
	m.repo.Modified = 3
	m.repo.Untracked = 1
	m.repo.IsWorktree = true
	m.repo.WorktreeName = "wt-demo"
	m.blocks[0].invalidate()
	m.refreshStream(true)
	vWT := m.View()
	for _, want := range []string{"feature-dir", "⎇ feat/demo", "+2", "~3", "?1", "wt:wt-demo", "worktree:wt-demo"} {
		if !strings.Contains(vWT, want) {
			t.Fatalf("expected %q in worktree view:\n%s", want, vWT)
		}
	}
}

func TestUIEconomyCommandAndStatsEfficiency(t *testing.T) {
	m := newTestModel(t)

	// Autocomplete filter "eco" finds /economy.
	matches := filterCommands(m.AllCommands(), "eco")
	if len(matches) == 0 || matches[0].Name != "/economy" {
		t.Fatalf("expected /economy match for 'eco', got %+v", matches)
	}

	// Default economy mode is false; toggle with /economy turns it ON.
	if m.eng.Config().EconomyMode || m.snap.EconomyMode {
		t.Fatalf("expected economy_mode=false by default")
	}
	m.runCommand("/economy")
	if !m.eng.Config().EconomyMode || !m.snap.EconomyMode {
		t.Fatalf("expected /economy toggle to enable economy_mode")
	}
	if v := m.View(); !strings.Contains(v, "eco") {
		t.Fatalf("expected eco badge in status bar:\n%s", v)
	}

	// Explicit /economy off turns it OFF.
	m.runCommand("/economy off")
	if m.eng.Config().EconomyMode || m.snap.EconomyMode {
		t.Fatalf("expected /economy off to disable economy_mode")
	}

	// Explicit /economy on turns it ON again.
	m.runCommand("/economy on")
	if !m.eng.Config().EconomyMode || !m.snap.EconomyMode {
		t.Fatalf("expected /economy on to enable economy_mode")
	}

	// /context and /config display economy status.
	m.runCommand("/context")
	m.runCommand("/config")
	var ctxJoined strings.Builder
	for _, b := range m.blocks {
		ctxJoined.WriteString(b.text)
	}
	if !strings.Contains(ctxJoined.String(), "economy: true") || !strings.Contains(ctxJoined.String(), "Economy mode:** true") {
		t.Fatalf("expected economy status in /context and /config output:\n%s", ctxJoined.String())
	}

	// /stats renders efficiency verdict & score when session with telemetry is loaded.
	r := m.eng.Repo()
	s, err := orchestrator.NewSession(r, "ui stats test", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.Phase = orchestrator.PhasePlan
	s.Status = orchestrator.StatusAwaitApprov
	if err := s.WriteDoc("PLAN.md", "# PLAN\n1. Test stats"); err != nil {
		t.Fatal(err)
	}
	s.Telemetry = &orchestrator.SessionTelemetry{}
	s.Telemetry.RecordCall("coder", "fast-m", &runner.Usage{
		InputTokens:  1000,
		OutputTokens: 200,
		TotalTokens:  1200,
	}, 0, orchestrator.CavemanFull)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := m.eng.Resume(s.ID); err != nil {
		t.Fatalf("Resume(%s) failed: %v", s.ID, err)
	}
	m.snap = m.eng.Snapshot()

	beforeBlocks := len(m.blocks)
	m.runCommand("/stats")
	if len(m.blocks) <= beforeBlocks {
		t.Fatalf("expected /stats to append a markdown block")
	}
	statsMD := m.blocks[len(m.blocks)-1].text
	if !strings.Contains(statsMD, "Efficiency:") || !strings.Contains(statsMD, orchestrator.EfficiencyIrit) || !strings.Contains(statsMD, "/100") {
		t.Fatalf("expected efficiency verdict & score in rendered /stats block:\n%s", statsMD)
	}
}

func TestMouseSelectionCopyPasteMultilineAndF5Retry(t *testing.T) {
	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	t.Setenv("TMUX", "")

	// 1. Verify footer hint includes F5 retry.
	v := m.View()
	wantFooter := "Shift+Tab mode · / cmd · @ ctx · ! bash · F5 retry · Ctrl+F search · Ctrl+O detail"
	if !strings.Contains(v, wantFooter) {
		t.Fatalf("expected footer hint %q in view:\n%s", wantFooter, v)
	}

	// 2. Mouse drag selection in viewport renders highlight and copies clean text on release.
	m.setViewportContent(tabStream, "\x1b[32m│ hello orbit world\x1b[0m\nsecond line here\n")
	m.vps[tabStream].SetYOffset(0)
	vpTop := m.viewportTopY()

	_, _ = m.Update(tea.MouseMsg{X: 2, Y: vpTop, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	_, _ = m.Update(tea.MouseMsg{X: 13, Y: vpTop, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion})

	vHighlight := m.View()
	if !strings.Contains(vHighlight, "\x1b[7m") {
		t.Fatalf("expected visual highlight (reverse video) during mouse drag selection")
	}

	_, _ = m.Update(tea.MouseMsg{X: 13, Y: vpTop, Button: tea.MouseButtonNone, Action: tea.MouseActionRelease})
	if !strings.Contains(buf.String(), "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 clipboard sequence on mouse release, got %q", buf.String())
	}
	if m.toastText != "Copied to clipboard" && m.toastText != "Sent OSC 52 (use Alt+M or Shift+drag if paste fails)" {
		t.Fatalf("unexpected clipboard toast %q", m.toastText)
	}
	if got := extractViewportSelection("\x1b[32m│ hello orbit world\x1b[0m\n", textSelection{hasRange: true, startLine: 0, startCol: 0, endLine: 0, endCol: 19}); got != "hello orbit world" {
		t.Fatalf("expected clean extracted text without ANSI/border, got %q", got)
	}

	// 3. Alt+M toggles mouse capture off/on.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}, Alt: true})
	if !m.mouseDisabled || cmd == nil {
		t.Fatalf("expected Alt+M to disable mouse capture")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}, Alt: true})
	if m.mouseDisabled || cmd == nil {
		t.Fatalf("expected second Alt+M to re-enable mouse capture")
	}

	// 4. Multi-line bracketed paste inserts into prompt without auto-submitting.
	beforeBlocks := len(m.blocks)
	_, _ = m.Update(tea.KeyMsg{
		Type:  tea.KeyRunes,
		Runes: []rune("line one\r\nline two\nline three"),
		Paste: true,
	})
	if len(m.blocks) != beforeBlocks {
		t.Fatalf("expected multi-line paste not to submit prompt")
	}
	if got := m.ta.Value(); got != "line one\nline two\nline three" {
		t.Fatalf("expected multi-line text in textarea, got %q", got)
	}
	m.ta.Reset()

	// 5. F5 triggers RetryLast (when idle with nothing to retry, reports a clear warning rather than panicking).
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyF5})
	if len(m.blocks) == beforeBlocks || !strings.Contains(m.blocks[len(m.blocks)-1].text, "nothing to retry") {
		t.Fatalf("expected F5 to invoke RetryLast and report status, got blocks=%+v", m.blocks[len(m.blocks)-1])
	}
}

func TestClipboardPlatformCandidates(t *testing.T) {
	if c := clipboardCopyCandidates("darwin"); len(c) == 0 || c[0][0] != "pbcopy" {
		t.Fatalf("expected pbcopy first on darwin, got %v", c)
	}
	if c := clipboardTextCandidates("darwin"); len(c) == 0 || c[0][0] != "pbpaste" {
		t.Fatalf("expected pbpaste first on darwin, got %v", c)
	}
	if c := clipboardImageCandidates("darwin"); len(c) == 0 || c[0][0] != "pngpaste" {
		t.Fatalf("expected pngpaste first on darwin, got %v", c)
	}
	if c := clipboardCopyCandidates("linux"); len(c) < 3 || c[0][0] != "wl-copy" {
		t.Fatalf("expected wl-copy/xclip/xsel on linux, got %v", c)
	}
}

func TestMouseDragAutoScrollAndWheelWhileSelectingCopiesFullRange(t *testing.T) {
	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	t.Setenv("TMUX", "")

	// Populate 60 lines (exceeds viewport height ~32) so scrolling is active.
	var sb strings.Builder
	for i := range 60 {
		sb.WriteString("line-")
		sb.WriteString(string(rune('0' + (i/10)%10)))
		sb.WriteString(string(rune('0' + i%10)))
		sb.WriteString(" content\n")
	}
	m.setViewportContent(tabStream, sb.String())
	m.vps[tabStream].SetYOffset(0)
	vpTop := m.viewportTopY()
	vpH := m.vps[tabStream].Height

	// Start selecting at line 0, col 0.
	_, _ = m.Update(tea.MouseMsg{X: 0, Y: vpTop, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !m.sel.active || m.sel.startLine != 0 {
		t.Fatalf("expected active selection at line 0, got %+v", m.sel)
	}

	// Drag past bottom edge -> auto-scrolls viewport down and schedules dragScrollTick.
	_, cmd := m.Update(tea.MouseMsg{X: 15, Y: vpTop + vpH + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion})
	if m.vps[tabStream].YOffset <= 0 {
		t.Fatalf("expected viewport to auto-scroll down when dragging past bottom edge, YOffset=%d", m.vps[tabStream].YOffset)
	}
	if m.sel.scrollDir != 1 || cmd == nil {
		t.Fatalf("expected continuous scrollDir=1 and tick cmd, got dir=%d cmd=%v", m.sel.scrollDir, cmd)
	}
	prevOffset := m.vps[tabStream].YOffset

	// Continuous drag-scroll tick scrolls further down and extends endLine.
	_, _ = m.Update(dragScrollTickMsg{})
	if m.vps[tabStream].YOffset != prevOffset+1 {
		t.Fatalf("expected dragScrollTickMsg to advance YOffset by 1, got %d -> %d", prevOffset, m.vps[tabStream].YOffset)
	}

	// Wheel scroll down while still dragging extends selection even further.
	beforeWheelEnd := m.sel.endLine
	_, _ = m.Update(tea.MouseMsg{X: 15, Y: vpTop + vpH - 1, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.sel.endLine <= beforeWheelEnd {
		t.Fatalf("expected wheel-down during drag to extend endLine, before=%d after=%d", beforeWheelEnd, m.sel.endLine)
	}

	// Release outside bottom edge -> keeps scrolled endLine, copies full multi-screen text to clipboard,
	// and MUST stay at the scrolled viewport position (not jump to bottom when toast appears or expires).
	offsetBeforeRelease := m.vps[tabStream].YOffset
	_, _ = m.Update(tea.MouseMsg{X: 15, Y: vpTop + vpH + 1, Button: tea.MouseButtonNone, Action: tea.MouseActionRelease})
	if m.sel.active || m.sel.scrollDir != 0 {
		t.Fatalf("expected selection finalized on release, got %+v", m.sel)
	}
	if m.toastText != "Copied to clipboard" && m.toastText != "Sent OSC 52 (use Alt+M or Shift+drag if paste fails)" {
		t.Fatalf("unexpected clipboard toast: %q", m.toastText)
	}
	if m.vps[tabStream].YOffset != offsetBeforeRelease {
		t.Fatalf("viewport jumped on selection release/toast: before=%d after=%d", offsetBeforeRelease, m.vps[tabStream].YOffset)
	}
	if !strings.Contains(buf.String(), "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 emitted on release, got %q", buf.String())
	}
	extracted := extractViewportSelection(m.vpContent[tabStream], m.sel)
	if !strings.Contains(extracted, "line-00 content") || !strings.Contains(extracted, "line-35 content") {
		t.Fatalf("expected extracted scrolled selection to span line-00..line-35+, got:\n%s", extracted)
	}

	// Toast expiration must also preserve the user's scroll position.
	m.toastUntil = time.Now().Add(-time.Second)
	_, _ = m.Update(tickMsg(time.Now()))
	if m.toastText != "" {
		t.Fatalf("expected toast cleared after expiry, got %q", m.toastText)
	}
	if m.vps[tabStream].YOffset != offsetBeforeRelease {
		t.Fatalf("viewport jumped when toast expired: want=%d got=%d", offsetBeforeRelease, m.vps[tabStream].YOffset)
	}
}

func TestCtrlCQuitConfirmationBackslashNewlineAndScrollIndicator(t *testing.T) {
	m := newTestModel(t)

	// 1. Ctrl+C with non-empty input clears input instead of quitting.
	m.ta.SetValue("draft prompt")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if m.ta.Value() != "" || m.confirmQuit || cmd != nil {
		t.Fatalf("expected Ctrl+C to clear input without quitting, val=%q confirmQuit=%v cmd=%v", m.ta.Value(), m.confirmQuit, cmd)
	}

	// 2. Ctrl+C when idle + empty opens quit confirmation bar instead of quitting.
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !m.confirmQuit || cmd != nil {
		t.Fatalf("expected confirmQuit=true without immediate quit, confirmQuit=%v cmd=%v", m.confirmQuit, cmd)
	}
	if v := m.View(); !strings.Contains(v, "Are you sure you want to quit orbit?") {
		t.Fatalf("expected quit confirmation bar in view:\n%s", v)
	}

	// 3. Pressing 'n' cancels quit cleanly.
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.confirmQuit || cmd != nil || m.toastText != "Quit cancelled" {
		t.Fatalf("expected 'n' to cancel quit, confirmQuit=%v cmd=%v toast=%q", m.confirmQuit, cmd, m.toastText)
	}

	// 4. Backslash + Enter inserts newline without submitting.
	beforeBlocks := len(m.blocks)
	m.ta.SetValue(`first line\`)
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.blocks) != beforeBlocks {
		t.Fatalf("expected backslash+Enter not to submit")
	}
	if got := m.ta.Value(); got != "first line\n" {
		t.Fatalf("expected newline inserted after backslash+Enter, got %q", got)
	}
	if v := m.View(); !strings.Contains(v, `Ctrl+J / \+Enter newline`) {
		t.Fatalf("expected newline hint pill while typing:\n%s", v)
	}
	m.ta.Reset()

	// 5. Scrolled-up indicator appears when viewport is not at bottom, clears on Ctrl+End.
	var sb strings.Builder
	for range 60 {
		sb.WriteString("scroll line\n")
	}
	m.setViewportContent(tabStream, sb.String())
	m.vps[tabStream].SetYOffset(0)
	if v := m.View(); !strings.Contains(v, "scrolled · Ctrl+End") {
		t.Fatalf("expected scrolled-up indicator in view:\n%s", v)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlEnd})
	if v := m.View(); strings.Contains(v, "scrolled · Ctrl+End") {
		t.Fatalf("expected scrolled-up indicator cleared after Ctrl+End:\n%s", v)
	}

	// 6. Ctrl+C then 'y' confirms quit and returns tea.Quit.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if m.confirmQuit || cmd == nil {
		t.Fatalf("expected 'y' on quit confirmation to return quit cmd")
	}
}

func TestSplashscreenLifecycleAndKeySkip(t *testing.T) {
	// Default newTestModel has showSplash == false for deterministic UI tests.
	m := newTestModel(t)
	if m.showSplash {
		t.Fatal("expected default Model.showSplash == false")
	}

	// EnableSplash activates splash view with ASCII logo & version.
	m.EnableSplash()
	if !m.showSplash {
		t.Fatal("expected EnableSplash() to set showSplash == true")
	}
	v := m.View()
	if !strings.Contains(v, "v"+m.version) || !strings.Contains(v, "press any key to skip") {
		t.Fatalf("splash view missing version or skip hint:\n%s", v)
	}
	if !strings.Contains(v, "●") || !strings.Contains(v, "◉") {
		t.Fatalf("splash view missing orbiting planet/star:\n%s", v)
	}

	// Splash and banner orbit grids keep constant width across all animation frames.
	for f := 0; f < len(splashOrbitPath); f++ {
		for r, ln := range renderSplashOrbitLines(f) {
			if got := lipgloss.Width(ln); got != 25 {
				t.Fatalf("splash orbit frame %d row %d: width=%d, want 25", f, r, got)
			}
		}
	}
	for f := 0; f < len(bannerOrbitPath); f++ {
		for r, ln := range renderOrbitLogoLines(f) {
			if got := lipgloss.Width(ln); got != 38 {
				t.Fatalf("banner orbit frame %d row %d: width=%d, want 38", f, r, got)
			}
		}
	}

	// animTickMsg advances animFrame while splash is active.
	_, cmd := m.Update(animTickMsg(time.Now()))
	if m.animFrame != 1 || cmd == nil {
		t.Fatalf("expected animFrame=1 and non-nil tick cmd, got frame=%d cmd=%v", m.animFrame, cmd)
	}

	// Any key skips splash without leaking into textarea.
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyEnter},
		{Type: tea.KeySpace},
		{Type: tea.KeyEsc},
		{Type: tea.KeyRunes, Runes: []rune{'x'}},
	} {
		m.EnableSplash()
		_, _ = m.Update(k)
		if m.showSplash {
			t.Fatalf("expected key %v to dismiss splash", k)
		}
		if m.ta.Value() != "" {
			t.Fatalf("expected skip key %v not to enter textarea, got %q", k, m.ta.Value())
		}
	}

	// splashDoneMsg also dismisses splash.
	m.EnableSplash()
	_, _ = m.Update(splashDoneMsg{})
	if m.showSplash {
		t.Fatal("expected splashDoneMsg to dismiss splash")
	}

	// Tiny terminal must not panic when rendering splash.
	m.EnableSplash()
	_, _ = m.Update(tea.WindowSizeMsg{Width: 16, Height: 4})
	if tiny := m.View(); !strings.Contains(tiny, "orbit") {
		t.Fatalf("expected tiny splash to contain orbit, got %q", tiny)
	}
}

func TestWaveLogoAnimationAndTopBarWidth(t *testing.T) {
	m := newTestModel(t)
	for _, w := range []int{80, 120} {
		_, _ = m.Update(tea.WindowSizeMsg{Width: w, Height: 30})
		for f := 0; f < 16; f++ {
			if got := lipgloss.Width(renderWaveText(orbitBrandMark, f)); got != 7 {
				t.Fatalf("frame %d: lipgloss.Width(renderWaveText) = %d, want 7", f, got)
			}
			_, cmd := m.Update(animTickMsg(time.Now()))
			if cmd == nil {
				t.Fatalf("frame %d: expected non-nil animTick cmd", f)
			}
			top := m.renderTopBar()
			firstLine := strings.SplitN(top, "\n", 2)[0]
			if lw := lipgloss.Width(firstLine); lw != w {
				t.Fatalf("width %d frame %d: topBar first line width = %d, want %d", w, f, lw, w)
			}
		}
	}
	if m.animFrame != 32 {
		t.Fatalf("expected animFrame=32 after 32 ticks, got %d", m.animFrame)
	}
}

func TestAutoUpdateNotificationAndSlashUpdate(t *testing.T) {
	m := newTestModel(t)

	// 1. Startup check error must be silent (no toast, no badge).
	_, _ = m.Update(updateCheckMsg{err: errors.New("offline"), manual: false})
	if m.updateAvailable != "" || m.toastText != "" {
		t.Fatalf("expected silent failure on background check, got avail=%q toast=%q", m.updateAvailable, m.toastText)
	}

	// 2. Startup check finding newer version sets badge, toast, and triggers auto-update cmd.
	_, autoCmd := m.Update(updateCheckMsg{
		res: updater.CheckResult{
			CurrentVersion:  m.version,
			LatestVersion:   "9.9.9",
			LatestTag:       "v9.9.9",
			UpdateAvailable: true,
		},
		manual: false,
	})
	if autoCmd == nil || !m.updateApplying {
		t.Fatalf("expected startup updateCheckMsg to trigger auto-update cmd, got autoCmd=%v updateApplying=%v", autoCmd != nil, m.updateApplying)
	}
	if m.updateAvailable != "v9.9.9" {
		t.Fatalf("expected updateAvailable=v9.9.9, got %q", m.updateAvailable)
	}
	if !strings.Contains(m.toastText, "v9.9.9") {
		t.Fatalf("expected toast to mention v9.9.9, got %q", m.toastText)
	}
	if v := m.View(); !strings.Contains(v, "⬆ v9.9.9 (/update)") {
		t.Fatalf("expected status bar update badge in View():\n%s", v)
	}

	// Reset updateApplying to test manual check and /update command cleanly.
	m.updateApplying = false
	_, manualCmd := m.Update(updateCheckMsg{
		res: updater.CheckResult{
			CurrentVersion:  m.version,
			LatestVersion:   "9.9.9",
			LatestTag:       "v9.9.9",
			UpdateAvailable: true,
		},
		manual: true,
	})
	if manualCmd != nil || m.updateApplying {
		t.Fatalf("expected manual check not to auto-apply, got manualCmd=%v updateApplying=%v", manualCmd != nil, m.updateApplying)
	}

	// 3. /update is indexed in slash popup.
	foundUpdateCmd := false
	for _, c := range m.AllCommands() {
		if c.Name == "/update" {
			foundUpdateCmd = true
			break
		}
	}
	if !foundUpdateCmd {
		t.Fatal("expected /update in AllCommands()")
	}

	// 4. /update with mock deps executes update and never returns tea.Quit.
	dir := t.TempDir()
	exePath := filepath.Join(dir, "orbit")
	if err := os.WriteFile(exePath, []byte("old-tui-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	payload := []byte("new-tui-bin-v9.9.9")
	_ = tw.WriteHeader(&tar.Header{Name: "orbit", Mode: 0o755, Size: int64(len(payload))})
	_, _ = tw.Write(payload)
	_ = tw.Close()
	_ = gz.Close()
	tarBytes := tarBuf.Bytes()
	sum := sha256.Sum256(tarBytes)
	checksums := hex.EncodeToString(sum[:]) + "  orbit_9.9.9_linux_amd64.tar.gz\n"

	m.updateDeps = &updater.Deps{
		GOOS:     "linux",
		GOARCH:   "amd64",
		ExecPath: func() (string, error) { return exePath, nil },
		ResolveLatestURL: func(_ context.Context, _ string) (string, error) {
			return "https://github.com/fajaramaulana/orbit/releases/tag/v9.9.9", nil
		},
		DownloadFile: func(_ context.Context, url, dstPath string) error {
			if strings.HasSuffix(url, "checksums.txt") {
				return os.WriteFile(dstPath, []byte(checksums), 0o644)
			}
			return os.WriteFile(dstPath, tarBytes, 0o644)
		},
	}

	cmd := m.runCommand("/update")
	if cmd == nil {
		t.Fatal("expected /update to return async update cmd")
	}
	msg := cmd()
	_, applyCmd := m.Update(msg)
	if applyCmd != nil {
		// Make sure applyCmd is not tea.Quit
		if _, isQuit := applyCmd().(tea.QuitMsg); isQuit {
			t.Fatal("TUI /update must never auto-quit")
		}
	}
	if m.updateApplying || m.updateAvailable != "" {
		t.Fatalf("expected updateApplying=false and updateAvailable cleared, got applying=%v avail=%q", m.updateApplying, m.updateAvailable)
	}
	if got, _ := os.ReadFile(exePath); string(got) != "new-tui-bin-v9.9.9" {
		t.Fatalf("binary not replaced: %q", string(got))
	}
	if strings.HasPrefix(m.toastText, "✓") || strings.Contains(m.renderHint(), "✓ ✓") {
		t.Fatalf("expected no duplicate checkmark in toast/hint, got toast=%q hint=%q", m.toastText, m.renderHint())
	}
}

func TestPickerBoundsAndResumeSelectionDoesNotPanic(t *testing.T) {
	m := newTestModel(t)

	// (a) Empty picker: end/G, enter, d, view() must not panic.
	m.openPicker(&picker{title: "Empty"})
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyEnd},
		{Type: tea.KeyRunes, Runes: []rune{'G'}},
		{Type: tea.KeyEnter},
	} {
		if m.mode == modePicker {
			_, _ = m.Update(k)
		}
	}
	emptyP := &picker{title: "Empty", onDelete: func(*Model, pickItem) tea.Cmd { return nil }}
	m.openPicker(emptyP)
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	if emptyP.cursor != 0 || emptyP.offset != 0 {
		t.Fatalf("expected empty picker cursor/offset=0, got %d/%d", emptyP.cursor, emptyP.offset)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	_ = emptyP.view(80)
	m.closePicker()

	// (b) Out-of-range negative & over-length cursor/offset: view, enter, d must clamp and not panic.
	var selected string
	var deleted string
	pNeg := &picker{
		title:  "Neg",
		items:  []pickItem{{label: "first", value: "v1"}, {label: "second", value: "v2"}},
		cursor: -5,
		offset: -3,
		onSelect: func(_ *Model, it pickItem) tea.Cmd {
			selected = it.value
			return nil
		},
	}
	_ = pNeg.view(80)
	if pNeg.cursor != 0 || pNeg.offset != 0 {
		t.Fatalf("expected clamped 0/0, got %d/%d", pNeg.cursor, pNeg.offset)
	}
	m.openPicker(pNeg)
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if selected != "v1" {
		t.Fatalf("expected first item selected, got %q", selected)
	}

	pOver := &picker{
		title:  "Over",
		items:  []pickItem{{label: "first", value: "v1"}, {label: "second", value: "v2"}},
		cursor: 99,
		offset: 50,
		onDelete: func(_ *Model, it pickItem) tea.Cmd {
			deleted = it.value
			return nil
		},
	}
	m.openPicker(pOver)
	if pOver.cursor != 1 || pOver.offset != 1 {
		t.Fatalf("expected clamped cursor/offset 1/1, got %d/%d", pOver.cursor, pOver.offset)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if deleted != "v2" {
		t.Fatalf("expected second item deleted, got %q", deleted)
	}

	// (c) modePicker with m.picker == nil must not panic.
	m.picker = nil
	m.setMode(modePicker)
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.mode == modePicker {
		t.Fatal("expected modePicker with nil picker to close")
	}

	// (d) End-to-end /resume picker on force-closed session (Discovery=nil), press Enter on first item.
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	cfg := orchestrator.DefaultConfig()
	cfg.AgyBin = "/bin/false"
	eng := orchestrator.New(t.TempDir(), cfg)
	t.Cleanup(eng.Shutdown)

	rm := New(eng, "0.2.0-test", "dark")
	rm.termOut = io.Discard
	_, _ = rm.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	sess, err := orchestrator.NewSession(rm.eng.Repo(), "force-closed task", rm.eng.Config().MaxIter)
	if err != nil {
		t.Fatal(err)
	}
	_ = rm.runCommand("/resume")
	if rm.mode != modePicker || rm.picker == nil || len(rm.picker.items) == 0 {
		t.Fatalf("expected /resume to open non-empty picker, got mode=%d picker=%v", rm.mode, rm.picker)
	}
	if rm.picker.items[0].value != sess.ID {
		t.Fatalf("expected first resume item %q, got %q", sess.ID, rm.picker.items[0].value)
	}
	_, _ = rm.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if rm.tab != tabStream {
		t.Fatalf("expected tabStream after /resume selection, got %d", rm.tab)
	}
	if rm.mode == modePicker {
		t.Fatal("expected picker closed after Enter")
	}
	if !rm.eng.WaitIdle(5 * time.Second) {
		t.Fatal("resumed interview job did not finish")
	}
}

func TestSlashPopupEnterBoundsGuard(t *testing.T) {
	m := newTestModel(t)

	// Empty matches + Enter must not panic and must close popup.
	m.slash.active = true
	m.slash.matches = nil
	m.slash.cursor = 2
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.slash.active {
		t.Fatal("expected slash popup closed when matches empty")
	}

	// Out-of-range cursor in renderSlashPopup + Tab must clamp without panic.
	m.slash.active = true
	m.slash.matches = []CommandDef{{Name: "/help", Description: "help"}}
	m.slash.cursor = 99
	rendered := m.renderSlashPopup(80)
	if m.slash.cursor != 0 || !strings.Contains(rendered, "/help") {
		t.Fatalf("expected renderSlashPopup to clamp cursor=0 and render /help, got cursor=%d out=%q", m.slash.cursor, rendered)
	}
	m.slash.cursor = 99
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.ta.Value() != "/help" {
		t.Fatalf("expected /help completed via Tab, got %q", m.ta.Value())
	}
}

func TestShowHelpGitPolicy(t *testing.T) {
	m := newTestModel(t)
	before := len(m.blocks)
	m.runCommand("/help")
	if len(m.blocks) != before+1 {
		t.Fatalf("expected 1 new block after /help, got %d", len(m.blocks)-before)
	}
	got := m.blocks[len(m.blocks)-1]
	if got.kind != bkMarkdown {
		t.Fatalf("expected bkMarkdown block, got %v", got.kind)
	}
	if strings.Contains(got.text, "Orbit **never** runs `git commit`/`git push`.") {
		t.Fatalf("help text still contains old global git ban:\n%s", got.text)
	}
	for _, want := range []string{"`LOOP`/`ASK`", "`DIRECT`", "`/quick`", "deleting branches or repositories"} {
		if !strings.Contains(got.text, want) {
			t.Fatalf("help text missing %q:\n%s", want, got.text)
		}
	}
}

func TestBannerLogoAnimation(t *testing.T) {
	m := newTestModel(t)
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if len(m.blocks) == 0 || m.blocks[0].kind != bkBanner {
		t.Fatalf("expected initial bkBanner block")
	}

	// Wide and narrow banners both render expected header text and orbiting planet.
	wide := m.renderBanner(110)
	if !strings.Contains(wide, "autonomous loop") || !strings.Contains(wide, "●") || !strings.Contains(wide, "✦") {
		t.Fatalf("wide banner missing subtitle or orbiting planet:\n%s", wide)
	}
	if narrow := m.renderBanner(60); !strings.Contains(narrow, "orbit") || !strings.Contains(narrow, "v"+m.version) {
		t.Fatalf("narrow banner missing orbit/version:\n%s", narrow)
	}

	// animTickMsg advances animFrame and refreshes the visible banner block.
	m.blocks[0].cache = "stale"
	m.blocks[0].dirty = false
	_, _ = m.Update(animTickMsg(time.Now()))
	if m.animFrame != 1 {
		t.Fatalf("expected animFrame=1, got %d", m.animFrame)
	}
	if m.blocks[0].cache == "stale" || m.blocks[0].dirty {
		t.Fatalf("expected banner block cache to refresh on animTickMsg, got dirty=%v cache=%q", m.blocks[0].dirty, m.blocks[0].cache)
	}
}

func TestCurrentLastAgentTextStreamingAndCopy(t *testing.T) {
	m := newTestModel(t)

	// Direct assignment fallback still works.
	m.lastAgentText = "fallback text"
	if got := m.currentLastAgentText(); got != "fallback text" {
		t.Fatalf("currentLastAgentText = %q, want fallback text", got)
	}

	// Streaming deltas populate currentLastAgentText before finalizeText.
	m.handleEngine(orchestrator.AgentStartMsg{Role: "coder", Model: "m1"})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "1. **Goal:** Choose?\n   *Default: Option A*\n"}})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "2. **Scope:** Standard?\n   *Default: Option B*\n"}})
	if got := m.currentLastAgentText(); got != "1. **Goal:** Choose?\n   *Default: Option A*\n2. **Scope:** Standard?\n   *Default: Option B*\n" {
		t.Fatalf("streaming currentLastAgentText = %q", got)
	}

	// AwaitDiscovery reads streaming text accurately.
	m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitDiscovery, Hint: "pick"})
	if len(m.discOpts) < 2 {
		t.Fatalf("discOpts len = %d, want >= 2 (%+v)", len(m.discOpts), m.discOpts)
	}

	// finalizeText flushes buffer into m.lastAgentText without losing characters.
	m.finalizeText()
	if m.lastAgentText != "1. **Goal:** Choose?\n   *Default: Option A*\n2. **Scope:** Standard?\n   *Default: Option B*\n" {
		t.Fatalf("flushed lastAgentText = %q", m.lastAgentText)
	}
	if got := m.currentLastAgentText(); got != m.lastAgentText {
		t.Fatalf("currentLastAgentText after flush = %q", got)
	}

	// Multi-step turn: KindText -> KindToolStart -> KindToolEnd -> KindText preserves earlier text.
	m.handleEngine(orchestrator.AgentStartMsg{Role: "coder", Model: "m1"})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "Part A. "}})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindToolStart, StepIndex: 1, Tool: &runner.ToolCall{Name: "read_file"}}})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindToolEnd, StepIndex: 1, Tool: &runner.ToolCall{Name: "read_file", Output: "ok"}}})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "Part B."}})
	if got := m.currentLastAgentText(); got != "Part A. Part B." {
		t.Fatalf("multi-step streaming currentLastAgentText = %q, want %q", got, "Part A. Part B.")
	}
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindStepDone}})
	if m.lastAgentText != "Part A. Part B." || m.currentLastAgentText() != "Part A. Part B." {
		t.Fatalf("multi-step finalized lastAgentText=%q current=%q", m.lastAgentText, m.currentLastAgentText())
	}
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: " Part C."}})
	m.handleEngine(orchestrator.AgentEndMsg{})
	if m.lastAgentText != "Part A. Part B. Part C." {
		t.Fatalf("multi-step after AgentEndMsg = %q", m.lastAgentText)
	}
}

func TestLayoutHeightsMatchRenderedComponents(t *testing.T) {
	check := func(t *testing.T, name string, m *Model) {
		t.Helper()
		m.layout()
		if got, want := m.topBarHeight(), lipgloss.Height(m.renderTopBar()); got != want {
			t.Errorf("%s: topBarHeight=%d, want %d", name, got, want)
		}
		wantPlan := 0
		if ps := m.renderPlanStrip(); ps != "" {
			wantPlan = lipgloss.Height(ps)
		}
		if got := m.planStripHeight(); got != wantPlan {
			t.Errorf("%s: planStripHeight=%d, want %d", name, got, wantPlan)
		}
		wantAgent := 0
		if as := m.renderAgentStrip(); as != "" {
			wantAgent = lipgloss.Height(as)
		}
		if got := m.agentStripHeight(); got != wantAgent {
			t.Errorf("%s: agentStripHeight=%d, want %d", name, got, wantAgent)
		}
		wantHint := 0
		if h := m.renderHint(); h != "" {
			wantHint = lipgloss.Height(h)
		}
		if got := m.hintHeight(); got != wantHint {
			t.Errorf("%s: hintHeight=%d, want %d", name, got, wantHint)
		}
		if got, want := m.statusBarHeight(), lipgloss.Height(m.renderStatus()); got != want {
			t.Errorf("%s: statusBarHeight=%d, want %d", name, got, want)
		}
		if got, want := m.inputHeight(), lipgloss.Height(m.renderInput()); got != want {
			t.Errorf("%s: inputHeight=%d, want %d", name, got, want)
		}
	}

	m := newTestModel(t)
	check(t, "normal", m)

	m.snap.Busy = true
	m.snap.Phase = orchestrator.PhaseCode
	m.snap.PlanTotal = 4
	m.snap.PlanDone = 2
	m.snap.PlanCurrent = "Step two"
	m.snap.Agents = []orchestrator.AgentActivity{{Name: "coder", Model: "m1", Status: "running", StartedAt: time.Now()}}
	m.ta.SetValue("line1\nline2\nline3")
	check(t, "busy+plan+agent+multiline", m)

	m.setToast("Saved!")
	check(t, "toast", m)

	m.mode = modeApproval
	check(t, "approval", m)

	m.mode = modePrompt
	m.slash.active = true
	m.slash.matches = []CommandDef{{Name: "help"}}
	check(t, "slash-popup", m)
}

func TestVerifyLinesCap(t *testing.T) {
	m := newTestModel(t)
	m.handleEngine(orchestrator.VerifyStartMsg{Step: verifier.Step{Name: "test", Cmd: "go test ./..."}})
	for i := range 2600 {
		m.handleEngine(orchestrator.VerifyLineMsg{Line: string(rune('a'+i%26)) + "-" + humanInt(i)})
	}
	v := m.verify
	if v == nil {
		t.Fatal("expected active verify block")
	}
	if len(v.lines) > 2048 {
		t.Fatalf("verify lines during stream = %d, expected <= 2048", len(v.lines))
	}
	m.handleEngine(orchestrator.VerifyEndMsg{Result: verifier.StepResult{ExitCode: 0}})
	if len(v.lines) > 2000 {
		t.Fatalf("verify lines after end = %d, want <= 2000", len(v.lines))
	}
	if got := v.lines[len(v.lines)-1]; got != string(rune('a'+2599%26))+"-"+humanInt(2599) {
		t.Fatalf("last verify line = %q", got)
	}
}

func TestClipboardSSHAndMouseCaptureConfig(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "10.0.0.1 51234 10.0.0.2 22")
	cfg := orchestrator.DefaultConfig()
	cfg.MouseCapture = false
	eng := orchestrator.New(t.TempDir(), cfg)
	defer eng.Shutdown()

	m := New(eng, "test", "dark")
	if !m.mouseDisabled {
		t.Fatalf("expected mouseDisabled=true when MouseCapture=false")
	}
	var buf strings.Builder
	m.termOut = &buf
	m.copyTextToClipboard("hello ssh")
	if !strings.Contains(buf.String(), "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 sequence over SSH, got %q", buf.String())
	}
	wantToast := "Sent OSC 52 (use Alt+M or Shift+drag if paste fails)"
	if m.toastText != wantToast {
		t.Fatalf("expected toast %q, got %q", wantToast, m.toastText)
	}
}

func TestCtrlCCopiesActiveSelection(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "10.0.0.1 51234 10.0.0.2 22")
	t.Setenv("TMUX", "")
	cfg := orchestrator.DefaultConfig()
	eng := orchestrator.New(t.TempDir(), cfg)
	defer eng.Shutdown()

	m := New(eng, "test", "dark")
	var buf strings.Builder
	m.termOut = &buf
	m.vpContent[tabStream] = "hello orbit world"
	m.sel = textSelection{
		hasRange:  true,
		startLine: 0,
		startCol:  6,
		endLine:   0,
		endCol:    11,
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if m.sel.hasRange {
		t.Fatalf("expected selection cleared after Ctrl+C copy")
	}
	if !strings.Contains(buf.String(), "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 sequence on Ctrl+C with active selection, got %q", buf.String())
	}
	if m.confirmQuit {
		t.Fatalf("Ctrl+C with active selection must not trigger quit confirmation")
	}
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestDecodePastedPNG(t *testing.T) {
	if maxPastedPNGBytes != 20<<20 {
		t.Fatalf("default maxPastedPNGBytes = %d, want %d", maxPastedPNGBytes, 20<<20)
	}
	rawPNG := testPNGBytes(t)
	b64 := base64.StdEncoding.EncodeToString(rawPNG)
	rawB64 := base64.RawStdEncoding.EncodeToString(rawPNG)
	wrapped := b64[:16] + "\r\n" + b64[16:32] + "\n" + b64[32:]

	t.Run("valid payloads", func(t *testing.T) {
		cases := []struct {
			name  string
			input string
		}{
			{"data URI lowercase", "data:image/png;base64," + b64},
			{"data URI uppercase", "  DATA:IMAGE/PNG;BASE64," + b64 + "\n"},
			{"raw wrapped base64", wrapped},
			{"unpadded raw base64", rawB64},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, detected, err := decodePastedPNG(tc.input)
				if err != nil || !detected {
					t.Fatalf("decodePastedPNG(%s) = (detected=%v, err=%v), want (true, nil)", tc.name, detected, err)
				}
				if !bytes.Equal(got, rawPNG) {
					t.Fatalf("decoded bytes mismatch: got %d bytes, want %d bytes", len(got), len(rawPNG))
				}
			})
		}
	})

	t.Run("non-PNG fallback", func(t *testing.T) {
		cases := []string{
			"",
			"   \n\t",
			"hello world",
			"aGVsbG8=",
			"iVBORw0KGgo is magic",
			"data:image/png;base64,...",
		}
		for _, in := range cases {
			got, detected, err := decodePastedPNG(in)
			if detected || err != nil || got != nil {
				t.Fatalf("decodePastedPNG(%q) = (len=%d, detected=%v, err=%v), want (nil, false, nil)", in, len(got), detected, err)
			}
		}
	})

	t.Run("corrupt base64", func(t *testing.T) {
		got, detected, err := decodePastedPNG("iVBORw0KGgo!!!bad!!!")
		if !detected || err == nil || got != nil {
			t.Fatalf("decodePastedPNG(corrupt) = (len=%d, detected=%v, err=%v), want (nil, true, err)", len(got), detected, err)
		}
	})

	t.Run("oversize", func(t *testing.T) {
		orig := maxPastedPNGBytes
		maxPastedPNGBytes = 32
		defer func() { maxPastedPNGBytes = orig }()

		got, detected, err := decodePastedPNG("data:image/png;base64," + b64)
		if !detected || err == nil || got != nil {
			t.Fatalf("decodePastedPNG(oversize) = (len=%d, detected=%v, err=%v), want (nil, true, err)", len(got), detected, err)
		}
	})
}

func TestBracketedPasteBase64PNGValid(t *testing.T) {
	rawPNG := testPNGBytes(t)
	b64 := base64.StdEncoding.EncodeToString(rawPNG)
	wrapped := b64[:16] + "\r\n" + b64[16:]

	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"data URI", "data:image/png;base64," + b64},
		{"raw wrapped", wrapped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(t)
			m.mode = modePrompt

			_, _ = m.Update(tea.KeyMsg{
				Type:  tea.KeyRunes,
				Runes: []rune(tc.payload),
				Paste: true,
			})

			val := m.ta.Value()
			if !strings.HasPrefix(val, "@") || !strings.HasSuffix(val, " ") {
				t.Fatalf("textarea = %q, want @<path> ", val)
			}
			savedPath := strings.TrimSuffix(strings.TrimPrefix(val, "@"), " ")
			gotBytes, err := os.ReadFile(savedPath)
			if err != nil {
				t.Fatalf("ReadFile(%q): %v", savedPath, err)
			}
			if !bytes.Equal(gotBytes, rawPNG) {
				t.Fatalf("saved file bytes mismatch: got %d, want %d", len(gotBytes), len(rawPNG))
			}
			if len(m.blocks) == 0 {
				t.Fatalf("expected info block after paste")
			}
			last := m.blocks[len(m.blocks)-1]
			if last.kind != bkInfo || last.level != orchestrator.LInfo {
				t.Fatalf("last block = (%v, %v), want (bkInfo, LInfo)", last.kind, last.level)
			}
		})
	}
}

func TestBracketedPasteNonPNGFallback(t *testing.T) {
	for _, payload := range []string{
		"aGVsbG8gd29ybGQ=",
		"data:image/png;base64,...",
	} {
		t.Run(payload, func(t *testing.T) {
			m := newTestModel(t)
			m.mode = modePrompt

			_, _ = m.Update(tea.KeyMsg{
				Type:  tea.KeyRunes,
				Runes: []rune(payload),
				Paste: true,
			})

			if got := m.ta.Value(); got != payload {
				t.Fatalf("textarea = %q, want %q", got, payload)
			}
			for _, b := range m.blocks {
				if b.kind == bkInfo && b.level == orchestrator.LError {
					t.Fatalf("unexpected error block: %q", b.text)
				}
			}
			attDir := filepath.Join(orchestrator.SessionsRoot(m.eng.Repo()), "attachments")
			if _, err := os.Stat(attDir); !os.IsNotExist(err) {
				t.Fatalf("expected no attachments dir created, stat err = %v", err)
			}
		})
	}
}

func TestBracketedPastePNGInvalidAndOversizeError(t *testing.T) {
	rawPNG := testPNGBytes(t)
	b64 := base64.StdEncoding.EncodeToString(rawPNG)

	assertErrorNoInsert := func(t *testing.T, m *Model) {
		t.Helper()
		if got := m.ta.Value(); got != "" {
			t.Fatalf("textarea = %q, want empty", got)
		}
		if len(m.blocks) == 0 {
			t.Fatalf("expected error block")
		}
		last := m.blocks[len(m.blocks)-1]
		if last.kind != bkInfo || last.level != orchestrator.LError {
			t.Fatalf("last block = (%v, %v), want (bkInfo, LError)", last.kind, last.level)
		}
	}

	t.Run("corrupt base64", func(t *testing.T) {
		m := newTestModel(t)
		m.mode = modePrompt
		_, _ = m.Update(tea.KeyMsg{
			Type:  tea.KeyRunes,
			Runes: []rune("data:image/png;base64,iVBORw0KGgo!!!bad!!!"),
			Paste: true,
		})
		assertErrorNoInsert(t, m)
	})

	t.Run("oversize PNG", func(t *testing.T) {
		orig := maxPastedPNGBytes
		maxPastedPNGBytes = 32
		defer func() { maxPastedPNGBytes = orig }()

		m := newTestModel(t)
		m.mode = modePrompt
		_, _ = m.Update(tea.KeyMsg{
			Type:  tea.KeyRunes,
			Runes: []rune("data:image/png;base64," + b64),
			Paste: true,
		})
		assertErrorNoInsert(t, m)
	})

	t.Run("SaveAttachment failure", func(t *testing.T) {
		m := newTestModel(t)
		m.mode = modePrompt
		sessionsRoot := orchestrator.SessionsRoot(m.eng.Repo())
		if err := os.MkdirAll(sessionsRoot, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(sessionsRoot, "attachments"), []byte("blocker"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		_, _ = m.Update(tea.KeyMsg{
			Type:  tea.KeyRunes,
			Runes: []rune("data:image/png;base64," + b64),
			Paste: true,
		})
		assertErrorNoInsert(t, m)
	})
}

func TestUIMemoryCommandAndContextDisplay(t *testing.T) {
	m := newTestModel(t)

	// Autocomplete filter "mem" matches /memory.
	matches := filterCommands(m.AllCommands(), "mem")
	found := false
	for _, c := range matches {
		if c.Name == "/memory" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected /memory match for 'mem', got %+v", matches)
	}

	// Default memory backend is off; status bar should not show "mem".
	if m.eng.Config().Memory.IsLocal() {
		t.Fatal("expected memory backend off by default")
	}
	if v := m.View(); strings.Contains(v, "🧠 mem") {
		t.Fatalf("did not expect mem badge when memory is off:\n%s", v)
	}

	// /memory local enables local backend and renders status badge.
	m.runCommand("/memory local")
	if !m.eng.Config().Memory.IsLocal() || m.snap.MemoryBackend != orchestrator.MemoryBackendLocal {
		t.Fatalf("expected /memory local to enable local backend, got cfg=%+v snap=%q", m.eng.Config().Memory, m.snap.MemoryBackend)
	}
	if v := m.View(); !strings.Contains(v, "mem") {
		t.Fatalf("expected mem badge in status bar:\n%s", v)
	}

	// /memory cap 2048 updates max_bytes.
	m.runCommand("/memory cap 2048")
	if m.eng.Config().Memory.MaxBytes != 2048 {
		t.Fatalf("expected memory max_bytes=2048, got %d", m.eng.Config().Memory.MaxBytes)
	}

	// Seed memory_summary.md and run /memory show, /config, /context.
	if _, err := orchestrator.WriteRepoMemory(m.repo, "## Facts\n- go test works", 2048); err != nil {
		t.Fatalf("WriteRepoMemory: %v", err)
	}
	m.runCommand("/memory show")
	m.runCommand("/config")
	m.runCommand("/context")

	var joined strings.Builder
	for _, b := range m.blocks {
		joined.WriteString(b.text)
	}
	out := joined.String()
	for _, want := range []string{"go test works", "Local memory:** `local` (cap: 2048 bytes)", "Local memory (`/memory`) | `local`"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in UI output:\n%s", want, out)
		}
	}

	// /memory clear removes memory_summary.md.
	m.runCommand("/memory clear")
	if _, err := orchestrator.ReadRepoMemory(m.repo, 2048); !os.IsNotExist(err) && err != orchestrator.ErrMemoryMissing {
		t.Fatalf("expected ErrMemoryMissing after /memory clear, got %v", err)
	}

	// /memory off disables local backend and removes badge.
	m.runCommand("/memory off")
	if m.eng.Config().Memory.IsLocal() || m.snap.MemoryBackend != orchestrator.MemoryBackendOff {
		t.Fatalf("expected /memory off to disable local backend")
	}
	if v := m.View(); strings.Contains(v, "🧠 mem") {
		t.Fatalf("did not expect mem badge after /memory off:\n%s", v)
	}
}

func TestTextareaMultilineAndSoftWrapVisibility(t *testing.T) {
	t.Run("multi-newline Ctrl+J keeps all lines visible", func(t *testing.T) {
		m := newTestModel(t)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		m.mode = modePrompt
		m.ta.Focus()

		lines := []string{"alpha-1", "bravo-2", "charlie-3", "delta-4", "echo-5"}
		for i, ln := range lines {
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(ln)})
			if i < len(lines)-1 {
				m.Update(tea.KeyMsg{Type: tea.KeyCtrlJ})
			}
		}

		if m.ta.Height() != len(lines) {
			t.Fatalf("ta.Height() = %d, want %d", m.ta.Height(), len(lines))
		}
		v := m.ta.View()
		for _, ln := range lines {
			if !strings.Contains(v, ln) {
				t.Fatalf("expected %q visible in textarea view:\n%s", ln, v)
			}
		}
	})

	t.Run("soft-wrap expands height and shows all wrapped lines", func(t *testing.T) {
		m := newTestModel(t)
		m.Update(tea.WindowSizeMsg{Width: 46, Height: 30})
		m.mode = modePrompt
		m.ta.Focus()

		// Inner width ~38; 3 distinct segments spanning >3 wrapped lines without '\n'.
		longPrompt := "FIRSTWORD_AAA bbbbbbbbbbbbbbbbbbbb SECONDWORD_BBB cccccccccccccccccccc THIRDWORD_CCC"
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(longPrompt)})

		wantLines := taVisualLines(m.ta.Value(), m.ta.Width())
		if wantLines < 3 {
			t.Fatalf("expected >=3 wrapped lines, got %d", wantLines)
		}
		if m.ta.Height() != wantLines {
			t.Fatalf("ta.Height() = %d, want %d", m.ta.Height(), wantLines)
		}
		v := m.ta.View()
		for _, tok := range []string{"FIRSTWORD_AAA", "SECONDWORD_BBB", "THIRDWORD_CCC"} {
			if !strings.Contains(v, tok) {
				t.Fatalf("expected wrapped token %q visible in textarea view:\n%s", tok, v)
			}
		}
	})

	t.Run("exceeding max height scrolls with indicator and cursor line visible", func(t *testing.T) {
		m := newTestModel(t)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 36})
		m.mode = modePrompt
		m.ta.Focus()

		var lines []string
		for i := 1; i <= 14; i++ {
			lines = append(lines, "line-"+strings.Repeat("x", 3)+string(rune('A'+i-1)))
		}
		m.ta.SetValue(strings.Join(lines, "\n"))
		m.ta.CursorEnd()
		m.layout()

		if m.ta.Height() != maxTextareaLines {
			t.Fatalf("ta.Height() = %d, want cap %d", m.ta.Height(), maxTextareaLines)
		}
		if m.vps[m.tab].Height < 3 {
			t.Fatalf("expected viewport height >= 3, got %d", m.vps[m.tab].Height)
		}
		view := m.View()
		if !strings.Contains(view, "↕ 14/14") {
			t.Fatalf("expected scroll indicator '↕ 14/14' in view:\n%s", view)
		}
		if !strings.Contains(m.ta.View(), lines[len(lines)-1]) {
			t.Fatalf("expected cursor line %q visible in scrolled textarea:\n%s", lines[len(lines)-1], m.ta.View())
		}
	})
}

func TestTextareaCapViewportMinAndGoalWizard(t *testing.T) {
	t.Run("short terminal caps textarea and preserves vh >= 3", func(t *testing.T) {
		m := newTestModel(t)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
		m.mode = modePrompt
		m.ta.Focus()

		m.ta.SetValue("1\n2\n3\n4\n5\n6\n7\n8\n9\n10")
		m.ta.CursorEnd()
		m.layout()

		if m.vps[m.tab].Height < 3 {
			t.Fatalf("viewport height = %d, want >= 3", m.vps[m.tab].Height)
		}
		if gotH := lipgloss.Height(m.View()); gotH > m.height {
			t.Fatalf("rendered height %d exceeds terminal height %d", gotH, m.height)
		}
	})

	t.Run("goal wizard expands m.ta and shows scroll indicator", func(t *testing.T) {
		m := newTestModel(t)
		m.Update(tea.WindowSizeMsg{Width: 90, Height: 30})
		m.openGoalWizard("")
		m.layout()

		m.ta.SetValue("Obj1\nObj2\nObj3\nObj4")
		m.ta.CursorEnd()
		m.layout()

		if m.ta.Height() != 4 {
			t.Fatalf("goal wizard ta.Height() = %d, want 4", m.ta.Height())
		}
		v := m.View()
		for _, tok := range []string{"Obj1", "Obj2", "Obj3", "Obj4"} {
			if !strings.Contains(v, tok) {
				t.Fatalf("expected %q visible in goal wizard view:\n%s", tok, v)
			}
		}

		// Exceed cap in goal wizard -> scroll indicator visible & vh >= 3.
		var many []string
		for i := 0; i < 12; i++ {
			many = append(many, "GoalLine"+string(rune('A'+i)))
		}
		m.ta.SetValue(strings.Join(many, "\n"))
		m.ta.CursorEnd()
		m.layout()

		if m.ta.Height() > maxTextareaLines {
			t.Fatalf("goal wizard ta.Height() = %d exceeds %d", m.ta.Height(), maxTextareaLines)
		}
		if m.vps[m.tab].Height < 3 {
			t.Fatalf("goal wizard viewport height = %d, want >= 3", m.vps[m.tab].Height)
		}
		if !strings.Contains(m.View(), "↕ 12/12") {
			t.Fatalf("expected scroll indicator '↕ 12/12' in goal wizard view:\n%s", m.View())
		}
	})
}

func TestUIProviderDisplayAndGracefulCapabilities(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "orbit-cfg", "config.toml"))

	binDir := t.TempDir()
	gemBin := filepath.Join(binDir, "gemini")
	if err := os.WriteFile(gemBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	repo := t.TempDir()
	cfg := orchestrator.DefaultConfig()
	cfg.Provider = "gemini"
	cfg.Effort = "high" // should be hidden in status bar because gemini Capabilities().Effort == false
	eng := orchestrator.New(repo, cfg)
	t.Cleanup(eng.Shutdown)

	m := New(eng, "0.2.0-test", "dark")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	v := m.View()
	if !strings.Contains(v, "autonomous loop · gemini") {
		t.Fatalf("expected banner to show active provider 'gemini', got:\n%s", v)
	}
	if !strings.Contains(v, "◆ gemini:gemini-2.5-pro") {
		t.Fatalf("expected status bar to show '◆ gemini:gemini-2.5-pro', got:\n%s", v)
	}
	if strings.Contains(v, "effort:high") {
		t.Fatalf("expected effort pill hidden when provider does not support Effort, got:\n%s", v)
	}

	// /effort and /mcp should display graceful non-error messages.
	m.runCommand("/effort high")
	m.runCommand("/mcp")
	streamView := m.View()
	if !strings.Contains(streamView, "does not support --effort") {
		t.Fatalf("expected graceful /effort info message, got:\n%s", streamView)
	}
	if !strings.Contains(streamView, "does not support MCP") {
		t.Fatalf("expected graceful /mcp info message, got:\n%s", streamView)
	}

	// /context, /config, and /status show active provider and gate unsupported capability fields.
	m.runCommand("/context")
	m.runCommand("/config")
	m.runCommand("/status")
	var mdAll strings.Builder
	for _, b := range m.blocks {
		mdAll.WriteString(b.text)
		mdAll.WriteByte('\n')
	}
	allText := mdAll.String()
	for _, want := range []string{"| Provider | `gemini` |", "- **Provider:** `gemini`", "**Provider:** `gemini` · **Model:** `gemini-2.5-pro`"} {
		if !strings.Contains(allText, want) {
			t.Errorf("expected %q in /context, /config, /status output:\n%s", want, allText)
		}
	}
	for _, forbidden := range []string{"effort:", "Coder mode", "Print timeout"} {
		if strings.Contains(allText, forbidden) {
			t.Errorf("expected unsupported capability field %q omitted for gemini, got:\n%s", forbidden, allText)
		}
	}

	// /provider opens the provider picker.
	m.runCommand("/provider")
	if m.mode != modePicker || m.picker == nil || !strings.Contains(m.picker.title, "provider") {
		t.Fatalf("expected /provider to open provider picker, got mode=%v picker=%+v", m.mode, m.picker)
	}

	// Switching provider via applyProvider invalidates banner block immediately without resize.
	codexBin := filepath.Join(binDir, "codex")
	if err := os.WriteFile(codexBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.closePicker()
	m.applyProvider("codex")
	if !strings.Contains(m.blocks[0].cache, "autonomous loop · codex") {
		t.Fatalf("expected banner block cache refreshed with new provider 'codex', got:\n%s", m.blocks[0].cache)
	}
	if !strings.Contains(m.blocks[0].cache, "gpt-5.4") {
		t.Fatalf("expected banner block cache refreshed with codex default model, got:\n%s", m.blocks[0].cache)
	}
}

func TestUIBudgetCommand(t *testing.T) {
	m := newTestModel(t)

	// Autocomplete matches /budget.
	matches := filterCommands(m.AllCommands(), "bud")
	found := false
	for _, c := range matches {
		if c.Name == "/budget" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected /budget in filterCommands(\"bud\"), got %+v", matches)
	}

	// Default inspect shows unlimited.
	m.runCommand("/budget")
	// Set 50000.
	m.runCommand("/budget 50000")
	if got := m.eng.Config().MaxSessionTokens; got != 50000 {
		t.Fatalf("expected MaxSessionTokens=50000, got %d", got)
	}
	// Inspect shows cap.
	m.runCommand("/budget")
	// /config shows Token budget.
	m.runCommand("/config")
	// Clear with off.
	m.runCommand("/budget off")
	if got := m.eng.Config().MaxSessionTokens; got != 0 {
		t.Fatalf("expected MaxSessionTokens=0 after /budget off, got %d", got)
	}
	// Invalid arg emits usage warning.
	m.runCommand("/budget bad")

	var all strings.Builder
	for _, b := range m.blocks {
		all.WriteString(b.text)
		all.WriteByte('\n')
	}
	out := all.String()
	for _, want := range []string{
		"Token budget: unlimited",
		"Token budget set to 50.0k tok",
		"0 / 50.0k tok",
		"**Token budget:** 50.0k tok",
		"usage: /budget [tokens|off]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in UI output:\n%s", want, out)
		}
	}
}

func TestUIPhaseModelCommands(t *testing.T) {
	m := newTestModel(t)

	m.runCommand("/model plan gpt-astra")
	if got := m.eng.Config().PlannerModel; got != "gpt-astra" {
		t.Fatalf("expected PlannerModel=gpt-astra, got %q", got)
	}

	m.runCommand("/model coder hydrogen")
	if got := m.eng.Config().CoderModel; got != "hydrogen" {
		t.Fatalf("expected CoderModel=hydrogen, got %q", got)
	}

	m.runCommand("/model reset")
	if cfg := m.eng.Config(); cfg.PlannerModel != "" || cfg.CoderModel != "" {
		t.Fatalf("expected phase models cleared after /model reset, got planner=%q coder=%q", cfg.PlannerModel, cfg.CoderModel)
	}
}

func TestCodeBlockSelectionAndCopyWhitespaceCleanup(t *testing.T) {
	// 1. cleanSelectionLine strips box borders and trailing whitespace while preserving leading indent.
	if got := cleanSelectionLine("│     fmt.Println(1)   \t"); got != "    fmt.Println(1)" {
		t.Fatalf("cleanSelectionLine border+indent mismatch: got %q", got)
	}
	if got := cleanSelectionLine("┃   return err ┃  "); got != "  return err" {
		t.Fatalf("cleanSelectionLine heavy border mismatch: got %q", got)
	}
	if got := cleanSelectionLine("╭────╮"); got != "" {
		t.Fatalf("cleanSelectionLine top border should be empty, got %q", got)
	}

	// 2. extractViewportSelection strips uniform outer margin & ANSI/padding, preserving relative indent.
	renderedBlock := strings.Join([]string{
		"\x1b[38;5;252m  func main() {   \x1b[0m   ",
		"\x1b[38;5;252m      if true {   \x1b[0m",
		"  ",
		"\x1b[38;5;252m          fmt.Println(\"hi\")  \x1b[0m ",
		"\x1b[38;5;252m      }\x1b[0m",
		"\x1b[38;5;252m  }\x1b[0m  ",
	}, "\n")
	wantCode := "func main() {\n    if true {\n\n        fmt.Println(\"hi\")\n    }\n}"

	// Drag starting at col 0.
	gotCol0 := extractViewportSelection(renderedBlock, textSelection{
		hasRange:  true,
		startLine: 0, startCol: 0,
		endLine: 5, endCol: 40,
	})
	if gotCol0 != wantCode {
		t.Fatalf("extractViewportSelection(col=0) mismatch:\nwant:\n%s\n\ngot:\n%s", wantCode, gotCol0)
	}

	// Drag starting at col 2 (right after the 2-space outer margin on line 0).
	gotCol2 := extractViewportSelection(renderedBlock, textSelection{
		hasRange:  true,
		startLine: 0, startCol: 2,
		endLine: 5, endCol: 40,
	})
	if gotCol2 != wantCode {
		t.Fatalf("extractViewportSelection(col=2) mismatch:\nwant:\n%s\n\ngot:\n%s", wantCode, gotCol2)
	}

	// 3. renderMarkdown strips trailing line spaces (both fallback lipgloss width padding and glamour).
	m := newTestModel(t)
	m.md = nil
	fallbackOut := m.renderMarkdown("  hello world", 80)
	for i, ln := range strings.Split(fallbackOut, "\n") {
		if strings.HasSuffix(ln, " ") || strings.HasSuffix(ln, "\t") {
			t.Fatalf("fallback renderMarkdown line %d has trailing whitespace: %q", i, ln)
		}
	}

	m.width = 82
	m.ensureRenderer()
	mdInput := "Here is code:\n\n```go\nfunc main() {\n    fmt.Println(\"hi\")\n}\n```"
	mdOut := m.renderMarkdown(mdInput, 80)
	for i, ln := range strings.Split(mdOut, "\n") {
		plain := stripANSI(ln)
		if strings.HasSuffix(plain, " ") || strings.HasSuffix(plain, "\t") {
			t.Fatalf("glamour renderMarkdown line %d has trailing whitespace in plain text: %q (raw=%q)", i, plain, ln)
		}
	}
	// Drag-selecting the rendered glamour code block also yields clean code without outer margin.
	mdLines := strings.Split(mdOut, "\n")
	firstCodeLine, lastCodeLine := -1, -1
	for i, ln := range mdLines {
		p := stripANSI(ln)
		if strings.Contains(p, "func main()") {
			firstCodeLine = i
		}
		if strings.TrimSpace(p) == "}" {
			lastCodeLine = i
		}
	}
	if firstCodeLine < 0 || lastCodeLine <= firstCodeLine {
		t.Fatalf("could not locate rendered code block lines in:\n%s", mdOut)
	}
	gotRenderedSel := extractViewportSelection(mdOut, textSelection{
		hasRange:  true,
		startLine: firstCodeLine, startCol: 0,
		endLine: lastCodeLine, endCol: 40,
	})
	wantRenderedCode := "func main() {\n    fmt.Println(\"hi\")\n}"
	if gotRenderedSel != wantRenderedCode {
		t.Fatalf("extractViewportSelection on glamour output mismatch:\nwant:\n%s\n\ngot:\n%s", wantRenderedCode, gotRenderedSel)
	}

	// 4. ExtractCopyTarget strips uniform outer indent and trailing spaces, preserving relative indent.
	indentedCodeResp := "Example:\n```go\n  func main() {   \n      fmt.Println(\"hi\")  \n  }\n```"
	gotCopy, kind := ExtractCopyTarget(indentedCodeResp, "")
	if kind != "last code block" || gotCopy != wantRenderedCode {
		t.Fatalf("ExtractCopyTarget indented code block mismatch: kind=%q\nwant:\n%s\n\ngot:\n%s", kind, wantRenderedCode, gotCopy)
	}
}

func TestSlashHandoffCommandAndPopup(t *testing.T) {
	m := newTestModel(t)

	cmds := m.AllCommands()
	var found bool
	for _, c := range cmds {
		if c.Name == "/handoff" {
			found = true
			if c.Args != "[focus]" || c.Category != "Context" {
				t.Fatalf("unexpected /handoff metadata: %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("expected /handoff registered in AllCommands")
	}
	if matches := filterCommands(cmds, "hand"); len(matches) == 0 || matches[0].Name != "/handoff" {
		t.Fatalf("expected /handoff first for 'hand', got %+v", matches)
	}

	// Running /handoff with no active session reports error and switches to tabStream.
	m.runCommand("/handoff")
	if m.tab != tabStream {
		t.Fatalf("expected tabStream, got %d", m.tab)
	}
	var errOut strings.Builder
	for _, b := range m.blocks {
		errOut.WriteString(b.text)
	}
	if !strings.Contains(errOut.String(), "no active session") {
		t.Fatalf("expected no active session error in blocks, got %q", errOut.String())
	}

	// With active session on tabPlan, /handoff <focus> creates child and switches to tabStream.
	s, err := orchestrator.NewSession(m.eng.Repo(), "ui handoff task", 4)
	if err != nil {
		t.Fatal(err)
	}
	s.Phase = orchestrator.PhasePlan
	s.Status = orchestrator.StatusAwaitApprov
	if err := s.WriteDoc("PLAN.md", "# PLAN\n- step 1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := m.eng.Resume(s.ID); err != nil {
		t.Fatal(err)
	}
	m.switchTab(tabPlan)
	if m.tab != tabPlan {
		t.Fatalf("expected tabPlan before /handoff, got %d", m.tab)
	}

	m.runCommand("/handoff narrow to parser")
	if m.tab != tabStream {
		t.Fatalf("expected tabStream after /handoff, got %d", m.tab)
	}
	snap := m.eng.Snapshot()
	if snap.SessionID == "" || snap.SessionID == s.ID {
		t.Fatalf("expected new active session ID != %s, got %s", s.ID, snap.SessionID)
	}
	child, err := orchestrator.LoadSession(m.eng.Repo(), snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentID != s.ID {
		t.Fatalf("expected child.ParentID == %s, got %s", s.ID, child.ParentID)
	}
	if !strings.Contains(child.ReadDoc("COMPACT.md"), "narrow to parser") {
		t.Fatalf("expected focus in child COMPACT.md, got:\n%s", child.ReadDoc("COMPACT.md"))
	}

	// Drain emitted engine messages through handleEngine to verify DocsMsg/MarkdownMsg.
	var sawDocs, sawMD bool
	for {
		select {
		case ev := <-m.eng.Events():
			if dm, ok := ev.(orchestrator.DocsMsg); ok && strings.Contains(dm.Plan, "step 1") {
				sawDocs = true
			}
			if mm, ok := ev.(orchestrator.MarkdownMsg); ok && strings.Contains(mm.Body, "Session Handoff") {
				sawMD = true
			}
			_ = m.handleEngine(ev)
		default:
			goto drained
		}
	}
drained:
	if !sawDocs || !sawMD {
		t.Fatalf("expected DocsMsg (%v) and MarkdownMsg (%v) emitted", sawDocs, sawMD)
	}
}

func TestUIMCPAddEnvAndAddJSONMasking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "orbit-cfg", "config.toml"))

	binDir := t.TempDir()
	agyBin := filepath.Join(binDir, "agy")
	if err := os.WriteFile(agyBin, []byte("#!/bin/sh\necho \"registered $@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gemBin := filepath.Join(binDir, "gemini")
	if err := os.WriteFile(gemBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	repo := t.TempDir()
	cfg := orchestrator.DefaultConfig()
	cfg.Provider = "agy"
	eng := orchestrator.New(repo, cfg)
	t.Cleanup(eng.Shutdown)

	m := New(eng, "0.2.0-test", "dark")
	m.historyPath = filepath.Join(home, "history.jsonl")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	addCmdStr := "/mcp add -e JIRA_API_TOKEN=tok123 mcp-atlassian -- docker run -i --rm -e JIRA_API_TOKEN ghcr.io/sooperset/mcp-atlassian:latest"
	m.recordPromptHistory(addCmdStr)
	cmd := m.runCommand(addCmdStr)
	if cmd == nil {
		t.Fatal("expected tea.Cmd from /mcp add")
	}
	msg := cmd()
	m.Update(msg)

	jsonCmdStr := `/mcp add-json {"mcpServers":{"mcp-atlassian":{"command":"docker","disabled":false,"args":["run","-i","--rm","-e","JIRA_API_TOKEN","ghcr.io/sooperset/mcp-atlassian:latest"],"env":{"JIRA_API_TOKEN":"tokjson456","READ_ONLY_MODE":"false"}}}}`
	m.recordPromptHistory(jsonCmdStr)
	cmd2 := m.runCommand(jsonCmdStr)
	if cmd2 == nil {
		t.Fatal("expected tea.Cmd from /mcp add-json")
	}
	msg2 := cmd2()
	m.Update(msg2)

	// Malformed env key with space must not leak secret to UI stream or history.
	badCmdStr := `/mcp add -e "JIRA TOKEN=leakme999" srv docker`
	m.recordPromptHistory(badCmdStr)
	if badCmd := m.runCommand(badCmdStr); badCmd != nil {
		t.Fatal("expected nil tea.Cmd for malformed /mcp add")
	}

	// Stream blocks must contain mcp-atlassian and ***, never raw tokens.
	var streamText strings.Builder
	for _, b := range m.blocks {
		streamText.WriteString(b.text)
		streamText.WriteByte('\n')
	}
	allStream := streamText.String()
	if !strings.Contains(allStream, "mcp-atlassian") || !strings.Contains(allStream, "***") {
		t.Fatalf("expected mcp-atlassian and *** in stream, got:\n%s", allStream)
	}
	for _, secret := range []string{"tok123", "tokjson456", "leakme999"} {
		if strings.Contains(allStream, secret) {
			t.Fatalf("secret %q leaked in UI stream:\n%s", secret, allStream)
		}
	}

	// History in memory and history.jsonl must be structurally masked.
	histJoined := strings.Join(m.history, "\n")
	if !strings.Contains(histJoined, "mcp-atlassian") || !strings.Contains(histJoined, "***") {
		t.Fatalf("expected masked entries in m.history, got:\n%s", histJoined)
	}
	if !strings.Contains(histJoined, `"disabled":false`) {
		t.Fatalf("expected \"disabled\":false preserved in JSON history, got:\n%s", histJoined)
	}
	histFileBytes, err := os.ReadFile(m.historyPath)
	if err != nil {
		t.Fatal(err)
	}
	histFile := string(histFileBytes)
	for _, secret := range []string{"tok123", "tokjson456", "leakme999"} {
		if strings.Contains(histJoined, secret) || strings.Contains(histFile, secret) {
			t.Fatalf("secret %q leaked in history: mem=%q file=%q", secret, histJoined, histFile)
		}
	}

	// Non-MCP provider (gemini) must reject /mcp add-json gracefully.
	m.applyProvider("gemini")
	if cmd3 := m.runCommand(jsonCmdStr); cmd3 != nil {
		t.Fatal("expected nil tea.Cmd for gemini /mcp add-json")
	}
	if !strings.Contains(m.View(), "does not support MCP") {
		t.Fatalf("expected non-MCP rejection message for gemini, got:\n%s", m.View())
	}
}

func TestSkillsInstinctsAndEvolveSlashCommands(t *testing.T) {
	m := newTestModel(t)

	// Seed an ECC SKILL.md pack and reload via /skills reload.
	skillDir := filepath.Join(orchestrator.SkillsDir(), "go-style")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: go-style\ndescription: Go style rules\norigin: ECC\ntags: [go]\n---\nKeep functions small and cohesive.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	m.runCommand("/skills reload")
	m.runCommand("/skills")
	m.runCommand("/skills show go-style")

	// Enable instincts, add manual instinct, list, and evolve to rules & skill.
	m.runCommand("/instincts on")
	if !m.eng.Config().Instincts.Enabled || !m.snap.InstinctsEnabled {
		t.Fatalf("expected /instincts on to enable instincts, got cfg=%+v snap=%v", m.eng.Config().Instincts, m.snap.InstinctsEnabled)
	}
	m.runCommand("/instincts add editing ui => keep handlers concise")
	m.runCommand("/instincts")

	// Add a high-confidence instinct for /evolve.
	if _, err := m.eng.AddManualInstinct(orchestrator.InstinctScopeProject, "testing ui", "assert rendered markdown", 0.85); err != nil {
		t.Fatal(err)
	}
	m.runCommand("/evolve rules")

	if _, err := m.eng.AddManualInstinct(orchestrator.InstinctScopeProject, "writing skills", "use ECC frontmatter", 0.88); err != nil {
		t.Fatal(err)
	}
	m.runCommand("/evolve skill my-pack")

	m.runCommand("/context")
	m.runCommand("/config")

	var joined strings.Builder
	for _, b := range m.blocks {
		joined.WriteString(b.text)
		joined.WriteByte('\n')
	}
	out := joined.String()
	for _, want := range []string{
		"go-style",
		"Keep functions small and cohesive.",
		"keep handlers concise",
		"Promoted 1 instinct(s) to persistent rules",
		"Promoted 1 instinct(s) into skill `my-pack`",
		"Skills (`/skills`)",
		"Instincts (`/instincts`)",
		"On-demand skills:",
		"Instincts:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in UI output:\n%s", want, out)
		}
	}
}

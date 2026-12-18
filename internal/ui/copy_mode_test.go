package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
	"github.com/fajaramaulana/orbit/internal/runner"

	tea "github.com/charmbracelet/bubbletea"
)

func TestExtractCodeBlocksAndBuildCopyItemsMultiTurn(t *testing.T) {
	blocks := ExtractCodeBlocks("Intro\n```go\n    func a() {\n        return\n    }\n```\nMid\n```bash\necho ok\n```")
	if len(blocks) != 2 {
		t.Fatalf("expected 2 code blocks, got %d", len(blocks))
	}
	if blocks[0].lang != "go" || blocks[0].code != "func a() {\n    return\n}" {
		t.Fatalf("unexpected block 0: %+v", blocks[0])
	}
	if blocks[1].lang != "bash" || blocks[1].code != "echo ok" {
		t.Fatalf("unexpected block 1: %+v", blocks[1])
	}

	responses := []agentResponse{
		{role: "Coder", text: "Old answer\n```py\nprint(1)\n```"},
		{role: "Review", text: "Latest answer\n```go\nfmt.Println(2)\n```"},
	}
	items := BuildCopyItems(responses)
	if len(items) != 4 {
		t.Fatalf("expected 4 items, got %d", len(items))
	}
	if items[0].index != 1 || items[0].role != "Review" || items[0].kind != "full response" {
		t.Fatalf("unexpected item 0: %+v", items[0])
	}
	if items[1].index != 2 || items[1].kind != "code block" || items[1].content != "fmt.Println(2)" {
		t.Fatalf("unexpected item 1: %+v", items[1])
	}
	if items[2].index != 3 || items[2].role != "Coder" || items[2].kind != "full response" {
		t.Fatalf("unexpected item 2: %+v", items[2])
	}
	if items[3].index != 4 || items[3].content != "print(1)" {
		t.Fatalf("unexpected item 3: %+v", items[3])
	}
}

func TestCopyCommandOpensPickerAndNumberNav(t *testing.T) {
	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	m.ready = true
	m.width, m.height = 80, 24
	m.recordAgentResponse("Coder", "First response\n```go\nprintln(1)\n```")
	m.recordAgentResponse("Review", "Second response\n```sh\necho hi\n```")

	if cmd := m.cmdCopy(""); cmd != nil {
		t.Fatalf("expected nil cmd from /copy picker open, got %v", cmd)
	}
	if m.mode != modePicker || m.picker == nil {
		t.Fatalf("expected modePicker with non-nil picker, got mode=%v", m.mode)
	}
	if !m.picker.numberNav {
		t.Fatalf("expected picker.numberNav=true")
	}

	// Press '2' to jump cursor to item #2 (index 1).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if m.picker.cursor != 1 {
		t.Fatalf("expected cursor=1 after pressing '2', got %d", m.picker.cursor)
	}

	// Press Enter to copy item #2.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.mode != modePrompt {
		t.Fatalf("expected modePrompt after Enter, got %v", m.mode)
	}
	if !strings.Contains(buf.String(), "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 output, got %q", buf.String())
	}

	// Re-open picker and press 'p' to open plain view.
	m.cmdCopy("")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if m.mode != modeCopyPlain || m.copyPlain == nil {
		t.Fatalf("expected modeCopyPlain after 'p' in picker, got mode=%v", m.mode)
	}
}

func TestCopyByIndexAndBackwardCompat(t *testing.T) {
	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	m.ready = true
	m.width, m.height = 80, 24

	oldResp := "Old answer\n```go\nfmt.Println(\"old\")\n```"
	newResp := "New answer\n```go\nfmt.Println(\"new\")\n```"
	m.recordAgentResponse("Coder", oldResp)
	m.recordAgentResponse("Coder", newResp)
	m.lastAgentText = newResp

	// /copy 3 -> oldResp full response (item #3).
	buf.Reset()
	m.cmdCopy("3")
	wantOSC := BuildOSC52(oldResp, false)
	if !strings.Contains(buf.String(), wantOSC) {
		t.Fatalf("expected /copy 3 to emit OSC 52 for item #3, got %q", buf.String())
	}

	// /copy 99 -> out of range warning.
	buf.Reset()
	prevBlocks := len(m.blocks)
	m.cmdCopy("99")
	if buf.Len() != 0 {
		t.Fatalf("expected no OSC 52 on invalid index, got %q", buf.String())
	}
	if len(m.blocks) <= prevBlocks || !strings.Contains(m.blocks[len(m.blocks)-1].text, "1-4") {
		t.Fatalf("expected valid range warning in blocks, got %+v", m.blocks[len(m.blocks)-1])
	}

	// /copy code -> last code block.
	buf.Reset()
	m.cmdCopy("code")
	if !strings.Contains(buf.String(), BuildOSC52(`fmt.Println("new")`, false)) {
		t.Fatalf("expected /copy code to copy latest code block, got %q", buf.String())
	}

	// /copy all -> full latest response.
	buf.Reset()
	m.cmdCopy("all")
	if !strings.Contains(buf.String(), BuildOSC52(newResp, false)) {
		t.Fatalf("expected /copy all to copy full latest response, got %q", buf.String())
	}
}

func TestCopyPlainModeCleanOutputAndMouseToggle(t *testing.T) {
	m := newTestModel(t)
	m.ready = true
	m.width, m.height = 40, 20
	m.mouseDisabled = false

	longURL := "https://example.com/very/long/path/that/exceeds/forty/columns/without/breaking"
	m.recordAgentResponse("Coder", "\x1b[31mRed Header\x1b[0m\n"+longURL)

	cmd := m.cmdCopy("raw")
	if m.mode != modeCopyPlain || m.copyPlain == nil {
		t.Fatalf("expected modeCopyPlain, got %v", m.mode)
	}
	if cmd == nil {
		t.Fatalf("expected tea.DisableMouse cmd, got nil")
	}
	if cmd() != tea.DisableMouse() {
		t.Fatalf("expected tea.DisableMouse() msg, got %T", cmd())
	}

	view := m.View()
	if strings.Contains(view, "\x1b") {
		t.Fatalf("expected zero ANSI escapes in plain view, got %q", view)
	}
	for _, border := range []string{"╭", "╰", "│", "┃"} {
		if strings.Contains(view, border) {
			t.Fatalf("expected no border char %q in plain view, got %q", border, view)
		}
	}
	if !strings.Contains(view, longURL) {
		t.Fatalf("expected long line preserved without artificial newline, got %q", view)
	}

	// Exit with Esc -> restore mouse.
	_, exitCmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.mode != modePrompt || m.copyPlain != nil {
		t.Fatalf("expected modePrompt after Esc, got mode=%v", m.mode)
	}
	if exitCmd == nil {
		t.Fatalf("expected restore mouse cmd on Esc")
	}
	// tea.Batch wraps cmds; check Disable/Enable by executing or checking single msg.
	msg := exitCmd()
	foundEnable := msg == tea.EnableMouseCellMotion()
	if !foundEnable {
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				if c != nil && c() == tea.EnableMouseCellMotion() {
					foundEnable = true
				}
			}
		}
	}
	if !foundEnable {
		t.Fatalf("expected tea.EnableMouseCellMotion() on Esc, got %T", msg)
	}
}

func TestCopyPlainModeScrollSwitchAndCopyKey(t *testing.T) {
	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	m.ready = true
	m.width, m.height = 80, 12

	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, "line content")
	}
	m.recordAgentResponse("Coder", "Older item")
	m.recordAgentResponse("Review", strings.Join(lines, "\n"))

	m.cmdCopy("raw")
	if m.copyPlain == nil || len(m.copyPlain.items) < 2 {
		t.Fatalf("expected at least 2 items in plain view")
	}

	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.copyPlain.offset != 1 {
		t.Fatalf("expected offset=1 after down, got %d", m.copyPlain.offset)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	if m.copyPlain.offset <= 1 {
		t.Fatalf("expected offset > 1 after pgdown, got %d", m.copyPlain.offset)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	if m.copyPlain.offset != len(m.copyPlain.lines)-1 {
		t.Fatalf("expected offset at end after G, got %d", m.copyPlain.offset)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	if m.copyPlain.offset != 0 {
		t.Fatalf("expected offset=0 after g, got %d", m.copyPlain.offset)
	}

	// Switch item with 'n' and 'p' and '2'.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.copyPlain.idx != 1 || m.copyPlain.offset != 0 {
		t.Fatalf("expected idx=1 offset=0 after 'n', got idx=%d offset=%d", m.copyPlain.idx, m.copyPlain.offset)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if m.copyPlain.idx != 0 {
		t.Fatalf("expected idx=0 after 'p', got %d", m.copyPlain.idx)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if m.copyPlain.idx != 1 {
		t.Fatalf("expected idx=1 after '2', got %d", m.copyPlain.idx)
	}

	// Press 'c' to copy active item while staying in modeCopyPlain.
	buf.Reset()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if m.mode != modeCopyPlain {
		t.Fatalf("expected to stay in modeCopyPlain after 'c', got %v", m.mode)
	}
	if !strings.Contains(buf.String(), BuildOSC52("Older item", false)) {
		t.Fatalf("expected OSC 52 for active item, got %q", buf.String())
	}
}

func TestCopyPlainRespectsMouseDisabledConfig(t *testing.T) {
	m := newTestModel(t)
	m.ready = true
	m.width, m.height = 80, 24
	m.mouseDisabled = true
	m.recordAgentResponse("Coder", "Hello")

	cmd := m.cmdCopy("raw")
	if cmd != nil {
		t.Fatalf("expected nil cmd when mouseDisabled=true, got %v", cmd)
	}
	exitCmd := m.closeCopyPlain()
	if exitCmd != nil {
		t.Fatalf("expected nil exitCmd when mouseDisabled=true, got %v", exitCmd)
	}
}

func TestAgentResponsesTrackedAcrossStreamMarkdownAndClear(t *testing.T) {
	m := newTestModel(t)
	m.ready = true
	m.width, m.height = 80, 24

	m.handleEngine(orchestrator.AgentStartMsg{Role: "Coder", Model: "test"})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "Streamed reply"}})
	m.handleEngine(orchestrator.AgentEndMsg{Duration: time.Second})
	m.handleEngine(orchestrator.MarkdownMsg{Body: "Report body"})

	items := m.collectCopyItems()
	if len(items) != 2 {
		t.Fatalf("expected 2 items (report + streamed), got %d: %+v", len(items), items)
	}
	if items[0].content != "Report body" || items[1].content != "Streamed reply" {
		t.Fatalf("unexpected tracked items: %+v", items)
	}

	m.handleEngine(orchestrator.ClearMsg{})
	if len(m.collectCopyItems()) != 0 {
		t.Fatalf("expected 0 items after ClearMsg, got %d", len(m.collectCopyItems()))
	}
}

func TestCopyPlainDeferredAwaitApprovalAndMouseRestore(t *testing.T) {
	m := newTestModel(t)
	m.ready = true
	m.width, m.height = 80, 24
	m.mouseDisabled = false
	m.recordAgentResponse("Coder", "Plan output")

	if cmd := m.cmdCopy("raw"); cmd == nil || cmd() != tea.DisableMouse() {
		t.Fatalf("expected tea.DisableMouse on /copy raw")
	}

	m.handleEngine(orchestrator.AwaitMsg{Mode: orchestrator.AwaitApproval, Hint: "Approve?"})
	if m.mode != modeCopyPlain || m.copyPlain == nil {
		t.Fatalf("expected AwaitApproval not to clobber modeCopyPlain, got mode=%v copyPlain=%v", m.mode, m.copyPlain)
	}
	if m.await != orchestrator.AwaitApproval {
		t.Fatalf("expected m.await=AwaitApproval, got %v", m.await)
	}

	_, exitCmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.mode != modeApproval || m.copyPlain != nil {
		t.Fatalf("expected deferred restore to modeApproval on Esc, got mode=%v copyPlain=%v", m.mode, m.copyPlain)
	}
	if exitCmd == nil {
		t.Fatalf("expected mouse restore cmd on Esc")
	}
	msg := exitCmd()
	foundEnable := msg == tea.EnableMouseCellMotion()
	if !foundEnable {
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				if c != nil && c() == tea.EnableMouseCellMotion() {
					foundEnable = true
				}
			}
		}
	}
	if !foundEnable {
		t.Fatalf("expected tea.EnableMouseCellMotion() on Esc, got %T", msg)
	}
}

func TestEmptyAgentTurnDoesNotRecordStaleResponse(t *testing.T) {
	m := newTestModel(t)
	m.ready = true
	m.width, m.height = 80, 24

	// Turn 1 emits text.
	m.handleEngine(orchestrator.AgentStartMsg{Role: "Coder", Model: "test"})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindText, Text: "Turn 1"}})
	m.handleEngine(orchestrator.AgentEndMsg{Duration: time.Second})

	// Intervening MarkdownMsg.
	m.handleEngine(orchestrator.MarkdownMsg{Body: "Review report"})

	// Turn 2 emits no text (empty KindResult + AgentEndMsg).
	m.handleEngine(orchestrator.AgentStartMsg{Role: "Reviewer", Model: "test"})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindResult, Response: ""}})
	m.handleEngine(orchestrator.AgentEndMsg{Duration: time.Second})

	items := m.collectCopyItems()
	if len(items) != 2 {
		t.Fatalf("expected 2 items without stale duplicate, got %d: %+v", len(items), items)
	}
	if items[0].content != "Review report" || items[0].role != "report" {
		t.Fatalf("expected latest item to be Review report, got %+v", items[0])
	}
	if items[1].content != "Turn 1" || items[1].role != "Coder" {
		t.Fatalf("expected older item to be Turn 1 (Coder), got %+v", items[1])
	}

	// Turn 3 emits non-streaming KindResult only (no KindText).
	m.handleEngine(orchestrator.AgentStartMsg{Role: "Planner", Model: "test"})
	m.handleEngine(orchestrator.AgentEventMsg{Ev: runner.Event{Kind: runner.KindResult, Response: "Plan text"}})
	m.handleEngine(orchestrator.AgentEndMsg{Duration: time.Second})

	items = m.collectCopyItems()
	if len(items) != 3 || items[0].content != "Plan text" || items[0].role != "Planner" {
		t.Fatalf("expected non-streaming KindResult recorded once at top, got %+v", items)
	}
}

func TestCopyPlainNarrowMobileViewportFitsWithinHeight(t *testing.T) {
	m := newTestModel(t)
	m.ready = true
	m.width, m.height = 36, 12

	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, "short body line")
	}
	m.recordAgentResponse("Coder", strings.Join(lines, "\n"))
	m.cmdCopy("raw")
	m.setToast("Sent OSC 52 (use Alt+M or Shift+drag if paste fails)")

	view := m.View()
	totalVisual := 0
	for _, ln := range strings.Split(view, "\n") {
		totalVisual += visualLineHeight(ln, m.width)
	}
	if totalVisual > m.height {
		t.Fatalf("narrow plain view overflowed height %d: got %d visual rows\n%s", m.height, totalVisual, view)
	}
}

func TestCopyLastResponseFallsBackToMarkdownReport(t *testing.T) {
	var buf bytes.Buffer
	m := newTestModel(t)
	m.termOut = &buf
	m.ready = true
	m.width, m.height = 80, 24

	report := "Summary\n```go\nfmt.Println(42)\n```"
	m.handleEngine(orchestrator.MarkdownMsg{Body: report})

	buf.Reset()
	m.cmdCopy("code")
	if !strings.Contains(buf.String(), BuildOSC52("fmt.Println(42)", false)) {
		t.Fatalf("expected /copy code to fallback to MarkdownMsg code block, got %q", buf.String())
	}

	buf.Reset()
	m.cmdCopy("all")
	if !strings.Contains(buf.String(), BuildOSC52(report, false)) {
		t.Fatalf("expected /copy all to fallback to MarkdownMsg full body, got %q", buf.String())
	}
}

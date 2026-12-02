package ui

import (
	"fmt"
	"strings"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	"github.com/charmbracelet/lipgloss"
)

type blockKind int

const (
	bkBanner blockKind = iota
	bkMarkdown
	bkStream
	bkTool
	bkInfo
	bkUser
	bkPhase
	bkVerify
)

const (
	stRunning = iota
	stOK
	stFail
)

type block struct {
	kind    blockKind
	text    string
	textBuf strings.Builder
	level   orchestrator.Level
	final   bool

	cache  string
	cacheW int
	dirty  bool

	// tool / verify
	name    string
	summary string
	output  string
	state   int
	dur     float64
	lines   []string
	code    int
}

func (b *block) running() bool {
	return (b.kind == bkTool || b.kind == bkVerify) && b.state == stRunning
}

func (b *block) invalidate() { b.dirty = true }

func (b *block) appendText(s string) {
	b.textBuf.WriteString(s)
}

func (b *block) bodyText() string {
	if b.textBuf.Len() > 0 {
		return b.textBuf.String()
	}
	return b.text
}

// render returns the block's rendered string for width w.
func (b *block) render(m *Model, w int) string {
	if !b.dirty && b.cacheW == w && b.cache != "" && !b.running() && (b.kind != bkStream || b.final) {
		return b.cache
	}
	var out string
	switch b.kind {
	case bkBanner:
		out = m.renderBanner(w)
	case bkMarkdown:
		out = m.renderMarkdown(b.text, w)
	case bkStream:
		body := b.bodyText()
		if b.final {
			out = m.renderMarkdown(body, w)
		} else {
			out = lipgloss.NewStyle().Width(max(1, w-2)).PaddingLeft(2).Render(strings.TrimRight(body, "\n")) + sDim.Render(" ▍")
		}
	case bkTool:
		out = renderTool(m, b, w)
	case bkInfo:
		out = renderInfo(b, w)
	case bkUser:
		out = "\n" + sUser.Width(max(1, w-2)).Render("❯ "+b.text)
	case bkPhase:
		title := " ◆ " + b.text + " "
		rest := max(0, w-lipgloss.Width(title)-4)
		out = "\n" + sFaint.Render("───") + sAccent.Render(title) + sFaint.Render(strings.Repeat("─", rest))
	case bkVerify:
		out = renderVerify(m, b, w)
	}
	b.cache, b.cacheW, b.dirty = out, w, false
	return out
}

func renderTool(m *Model, b *block, w int) string {
	var icon string
	switch b.state {
	case stRunning:
		icon = sInfo.Render(m.spin.View())
	case stOK:
		icon = sOK.Render("✓")
	default:
		icon = sFail.Render("✗")
	}
	hasOut := strings.TrimSpace(b.output) != ""
	fold := ""
	if hasOut {
		if m.expandTools {
			fold = sFaint.Render("▾ ")
		} else {
			fold = sFaint.Render("▸ ")
		}
	}
	head := fmt.Sprintf("  %s %s%s %s", sFaint.Render("│"), fold, icon, sBold.Render(b.name))
	if b.summary != "" {
		head += "  " + sDim.Render(b.summary)
	}
	if b.state != stRunning && b.dur > 0 {
		head += sFaint.Render(fmt.Sprintf("  %.1fs", b.dur))
	}
	head = truncStr(head, w)
	if !hasOut {
		return head
	}
	rawLines := strings.Split(strings.TrimRight(b.output, "\n"), "\n")
	if m.expandTools {
		shown := tail(rawLines, 40)
		var lines []string
		if len(rawLines) > len(shown) {
			lines = append(lines, sFaint.Render(fmt.Sprintf("  │   … %d earlier lines", len(rawLines)-len(shown))))
		}
		for _, ln := range shown {
			lines = append(lines, "  │   "+truncStr(expandTabs(ln), max(10, w-8)))
		}
		st := sDim
		if b.state == stFail {
			st = sFail.UnsetBold()
		}
		return head + "\n" + st.Render(strings.Join(lines, "\n"))
	}
	if b.state == stFail {
		shown := tail(rawLines, 4)
		var lines []string
		for _, ln := range shown {
			lines = append(lines, "  │   "+truncStr(expandTabs(ln), max(10, w-8)))
		}
		if len(rawLines) > 4 {
			lines = append(lines, sFaint.Render("  │   … Ctrl+O for full details"))
		}
		head += "\n" + sFail.UnsetBold().Render(strings.Join(lines, "\n"))
	}
	return head
}

func renderInfo(b *block, w int) string {
	st := sInfo
	switch b.level {
	case orchestrator.LWarn:
		st = sWarn
	case orchestrator.LError:
		st = sFail
	case orchestrator.LSuccess:
		st = sOK
	case orchestrator.LDim:
		st = sDim
	}
	return lipgloss.NewStyle().PaddingLeft(2).Width(w).Render(st.Render(b.text))
}

func renderVerify(m *Model, b *block, w int) string {
	var icon string
	switch b.state {
	case stRunning:
		icon = sInfo.Render(m.spin.View())
	case stOK:
		icon = sOK.Render("✓")
	default:
		icon = sFail.Render("✗")
	}
	fold := ""
	if len(b.lines) > 0 {
		if m.expandTools {
			fold = sFaint.Render("▾ ")
		} else {
			fold = sFaint.Render("▸ ")
		}
	}
	head := fmt.Sprintf("  %s%s %s  %s", fold, icon, sBold.Render(b.name), sDim.Render("$ "+oneLine(b.summary)))
	if b.state != stRunning {
		if b.state == stOK {
			head += sFaint.Render(fmt.Sprintf("  %.1fs", b.dur))
		} else {
			head += sFail.UnsetBold().Render(fmt.Sprintf("  exit %d · %.1fs", b.code, b.dur))
		}
	}
	head = truncStr(head, w)
	n := 0
	if m.expandTools {
		n = 120
	} else {
		switch b.state {
		case stRunning:
			n = 6
		case stFail:
			n = 10
		}
	}
	if n == 0 || len(b.lines) == 0 {
		return head
	}
	shown := tail(b.lines, n)
	var body []string
	if len(b.lines) > n {
		hint := "full log in session directory"
		if !m.expandTools {
			hint = "Ctrl+O to expand"
		}
		body = append(body, sFaint.Render(fmt.Sprintf("      … %d earlier lines (%s)", len(b.lines)-n, hint)))
	}
	for _, ln := range shown {
		body = append(body, sDim.Render("      "+truncStr(expandTabs(ln), max(10, w-8))))
	}
	return head + "\n" + strings.Join(body, "\n")
}

func tail(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:119] + "…"
	}
	return s
}

func expandTabs(s string) string { return strings.ReplaceAll(s, "\t", "    ") }

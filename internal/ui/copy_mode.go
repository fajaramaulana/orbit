package ui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	maxAgentResponses = 30
	maxCopyItems      = 50
)

var fencedCodeLangRe = regexp.MustCompile("(?s)```([a-zA-Z0-9_+-]*)[ \\t]*\\r?\\n(.*?)\\r?\\n```")

type agentResponse struct {
	role string
	text string
}

type codeBlock struct {
	lang string
	code string
}

type copyItem struct {
	index   int
	kind    string
	lang    string
	role    string
	label   string
	desc    string
	content string
}

type copyPlainState struct {
	items        []copyItem
	idx          int
	lines        []string
	offset       int
	restoreMouse bool
}

func (m *Model) recordAgentResponse(role, text string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	r := strings.TrimSpace(role)
	if r == "" {
		r = "AI"
	}
	if n := len(m.agentResponses); n > 0 && m.agentResponses[n-1].text == trimmed {
		if m.agentResponses[n-1].role == "AI" && r != "AI" {
			m.agentResponses[n-1].role = r
		}
		return
	}
	m.agentResponses = append(m.agentResponses, agentResponse{
		role: r,
		text: trimmed,
	})
	if len(m.agentResponses) > maxAgentResponses {
		m.agentResponses = m.agentResponses[len(m.agentResponses)-maxAgentResponses:]
	}
}

// ExtractCodeBlocks extracts all fenced code blocks from a Markdown response,
// normalizing line endings and stripping uniform outer indentation.
func ExtractCodeBlocks(resp string) []codeBlock {
	trimmed := strings.TrimSpace(resp)
	if trimmed == "" {
		return nil
	}
	matches := fencedCodeLangRe.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]codeBlock, 0, len(matches))
	for _, match := range matches {
		lang := strings.TrimSpace(match[1])
		raw := strings.TrimRight(strings.ReplaceAll(match[2], "\r\n", "\n"), "\n")
		lines := strings.Split(raw, "\n")
		for i, ln := range lines {
			lines[i] = strings.TrimRight(ln, " \t")
		}
		stripLeadingSpaces(lines, commonLeadingSpaces(lines))
		code := strings.Join(lines, "\n")
		if strings.TrimSpace(code) == "" {
			continue
		}
		out = append(out, codeBlock{lang: lang, code: code})
	}
	return out
}

// BuildCopyItems builds a numbered list of copyable full responses and
// separated code blocks ordered from newest to oldest.
func BuildCopyItems(responses []agentResponse) []copyItem {
	if len(responses) == 0 {
		return nil
	}
	var items []copyItem
	for i := len(responses) - 1; i >= 0; i-- {
		r := responses[i]
		text := strings.TrimSpace(r.text)
		if text == "" {
			continue
		}
		role := strings.TrimSpace(r.role)
		if role == "" {
			role = "AI"
		}
		items = append(items, copyItem{
			index:   len(items) + 1,
			kind:    "full response",
			role:    role,
			label:   fmt.Sprintf("[%s] Full response", role),
			desc:    oneLine(text),
			content: text,
		})
		if len(items) >= maxCopyItems {
			break
		}
		blocks := ExtractCodeBlocks(text)
		for bi, cb := range blocks {
			lang := cb.lang
			if lang == "" {
				lang = "text"
			}
			lbl := fmt.Sprintf("[%s] Code (%s)", role, lang)
			if len(blocks) > 1 {
				lbl = fmt.Sprintf("[%s] Code #%d (%s)", role, bi+1, lang)
			}
			items = append(items, copyItem{
				index:   len(items) + 1,
				kind:    "code block",
				lang:    cb.lang,
				role:    role,
				label:   lbl,
				desc:    oneLine(cb.code),
				content: cb.code,
			})
			if len(items) >= maxCopyItems {
				break
			}
		}
		if len(items) >= maxCopyItems {
			break
		}
	}
	return items
}

func (m *Model) collectCopyItems() []copyItem {
	responses := make([]agentResponse, len(m.agentResponses))
	copy(responses, m.agentResponses)
	if cur := strings.TrimSpace(m.currentLastAgentText()); cur != "" {
		seen := false
		for _, r := range responses {
			if r.text == cur {
				seen = true
				break
			}
		}
		if !seen {
			role := strings.TrimSpace(m.curAgentRole)
			if role == "" {
				role = "AI"
			}
			responses = append(responses, agentResponse{role: role, text: cur})
		}
	}
	return BuildCopyItems(responses)
}

func (m *Model) cmdCopy(rest string) tea.Cmd {
	fields := strings.Fields(strings.TrimSpace(rest))
	if len(fields) == 0 {
		m.openCopyPicker()
		return nil
	}
	sub := strings.ToLower(fields[0])
	switch sub {
	case "code", "all":
		m.copyLastResponse(sub)
		return nil
	case "raw", "plain":
		items := m.collectCopyItems()
		if len(items) == 0 {
			m.addInfo(orchestrator.LWarn, "No AI response to copy yet.")
			return nil
		}
		idx := 0
		if len(fields) > 1 {
			arg := strings.ToLower(fields[1])
			switch arg {
			case "code":
				for i, it := range items {
					if it.kind == "code block" {
						idx = i
						break
					}
				}
			case "all":
				idx = 0
			default:
				n, err := strconv.Atoi(arg)
				if err != nil {
					m.addInfo(orchestrator.LWarn, "usage: /copy [num|raw [num|code]|code|all]")
					return nil
				}
				if n < 1 || n > len(items) {
					m.addInfo(orchestrator.LWarn, fmt.Sprintf("Invalid copy index %d (valid range: 1-%d).", n, len(items)))
					return nil
				}
				idx = n - 1
			}
		}
		return m.openCopyPlain(items, idx)
	default:
		if n, err := strconv.Atoi(sub); err == nil {
			items := m.collectCopyItems()
			if len(items) == 0 {
				m.addInfo(orchestrator.LWarn, "No AI response to copy yet.")
				return nil
			}
			if n < 1 || n > len(items) {
				m.addInfo(orchestrator.LWarn, fmt.Sprintf("Invalid copy index %d (valid range: 1-%d).", n, len(items)))
				return nil
			}
			it := items[n-1]
			m.copyWithFeedback(it.content, fmt.Sprintf("#%d (%s)", it.index, it.kind))
			return nil
		}
		m.addInfo(orchestrator.LWarn, "usage: /copy [num|raw [num|code]|code|all]")
		return nil
	}
}

func (m *Model) openCopyPicker() {
	items := m.collectCopyItems()
	if len(items) == 0 {
		m.addInfo(orchestrator.LWarn, "No AI response to copy yet.")
		return
	}
	pickItems := make([]pickItem, len(items))
	for i, it := range items {
		pickItems[i] = pickItem{
			label: fmt.Sprintf("%d. %s", it.index, it.label),
			desc:  it.desc,
			value: strconv.Itoa(it.index),
		}
	}
	m.openPicker(&picker{
		title:     "📋 Copy AI response / code block",
		hint:      "↑/↓ or 1-9 select · Enter copy · p/v/r plain view · Esc cancel",
		numberNav: true,
		items:     pickItems,
		onSelect: func(m *Model, it pickItem) tea.Cmd {
			idx, err := strconv.Atoi(it.value)
			if err != nil || idx < 1 || idx > len(items) {
				return nil
			}
			chosen := items[idx-1]
			m.copyWithFeedback(chosen.content, fmt.Sprintf("#%d (%s)", chosen.index, chosen.kind))
			return nil
		},
		onSecondary: func(m *Model, it pickItem) tea.Cmd {
			idx, err := strconv.Atoi(it.value)
			if err != nil || idx < 1 || idx > len(items) {
				idx = 1
			}
			return m.openCopyPlain(items, idx-1)
		},
	})
}

func cleanPlainLines(content string) []string {
	clean := stripANSI(strings.ReplaceAll(content, "\r\n", "\n"))
	return strings.Split(clean, "\n")
}

func (m *Model) openCopyPlain(items []copyItem, idx int) tea.Cmd {
	if len(items) == 0 {
		return nil
	}
	idx = clamp(idx, 0, len(items)-1)
	restoreMouse := !m.mouseDisabled
	m.copyPlain = &copyPlainState{
		items:        items,
		idx:          idx,
		lines:        cleanPlainLines(items[idx].content),
		offset:       0,
		restoreMouse: restoreMouse,
	}
	m.setMode(modeCopyPlain)
	if restoreMouse {
		return tea.DisableMouse
	}
	return nil
}

func (m *Model) closeCopyPlain() tea.Cmd {
	restore := m.copyPlain != nil && m.copyPlain.restoreMouse && !m.mouseDisabled
	m.copyPlain = nil
	if m.await == orchestrator.AwaitApproval {
		m.setMode(modeApproval)
	} else {
		m.setMode(modePrompt)
	}
	if restore {
		return tea.EnableMouseCellMotion
	}
	return nil
}

func (m *Model) copyPlainHeaderFooter() (header, footer string) {
	cp := m.copyPlain
	if cp == nil || len(cp.items) == 0 {
		return "", ""
	}
	it := cp.items[cp.idx]
	header = fmt.Sprintf("[%d/%d] %s", cp.idx+1, len(cp.items), it.label)
	if m.toastText != "" && time.Now().Before(m.toastUntil) {
		header += " - " + m.toastText
	}
	off := clamp(cp.offset, 0, max(0, len(cp.lines)-1))
	footer = fmt.Sprintf("line %d/%d | Esc close | c copy | n/p or 1-9 switch | up/down scroll", off+1, max(1, len(cp.lines)))
	return header, footer
}

func (m *Model) copyPlainBodyHeight(header, footer string, w int) int {
	h := m.height
	if h <= 0 {
		h = 24
	}
	return max(1, h-visualLineHeight(header, w)-visualLineHeight(footer, w)-2)
}

func (cp *copyPlainState) switchItem(idx int) {
	if len(cp.items) == 0 {
		return
	}
	idx = clamp(idx, 0, len(cp.items)-1)
	cp.idx = idx
	cp.lines = cleanPlainLines(cp.items[idx].content)
	cp.offset = 0
}

func (m *Model) handleCopyPlainKey(k tea.KeyMsg) tea.Cmd {
	if m.copyPlain == nil {
		return m.closeCopyPlain()
	}
	cp := m.copyPlain
	maxOff := max(0, len(cp.lines)-1)
	w := m.width
	if w <= 0 {
		w = 80
	}
	header, footer := m.copyPlainHeaderFooter()
	page := max(1, m.copyPlainBodyHeight(header, footer, w)-1)

	switch k.String() {
	case "esc", "q", "ctrl+c":
		return m.closeCopyPlain()
	case "up", "k":
		cp.offset = max(0, cp.offset-1)
	case "down", "j":
		cp.offset = min(maxOff, cp.offset+1)
	case "pgup", "b", "ctrl+u":
		cp.offset = max(0, cp.offset-page)
	case "pgdown", " ", "f", "ctrl+d":
		cp.offset = min(maxOff, cp.offset+page)
	case "home", "g":
		cp.offset = 0
	case "end", "G":
		cp.offset = maxOff
	case "n", "right", "l":
		if cp.idx < len(cp.items)-1 {
			cp.switchItem(cp.idx + 1)
		}
	case "p", "left", "h":
		if cp.idx > 0 {
			cp.switchItem(cp.idx - 1)
		}
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		idx := int(k.String()[0] - '1')
		if idx < len(cp.items) {
			cp.switchItem(idx)
		}
	case "c", "enter":
		if len(cp.items) > 0 {
			it := cp.items[cp.idx]
			m.copyWithFeedback(it.content, fmt.Sprintf("#%d (%s)", it.index, it.kind))
		}
	}
	cp.offset = clamp(cp.offset, 0, maxOff)
	return nil
}

func visualLineHeight(ln string, width int) int {
	if width <= 0 {
		return 1
	}
	n := utf8.RuneCountInString(ln)
	if n == 0 {
		return 1
	}
	return 1 + (n-1)/width
}

func (m *Model) renderCopyPlain() string {
	cp := m.copyPlain
	if cp == nil || len(cp.items) == 0 {
		return ""
	}
	w := m.width
	if w <= 0 {
		w = 80
	}
	header, footer := m.copyPlainHeaderFooter()
	bodyH := m.copyPlainBodyHeight(header, footer, w)
	off := clamp(cp.offset, 0, max(0, len(cp.lines)-1))

	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n\n")

	usedRows := 0
	for i := off; i < len(cp.lines); i++ {
		ln := cp.lines[i]
		vh := visualLineHeight(ln, w)
		if i > off && usedRows+vh > bodyH {
			break
		}
		b.WriteString(ln)
		b.WriteByte('\n')
		usedRows += vh
		if usedRows >= bodyH {
			break
		}
	}

	b.WriteByte('\n')
	b.WriteString(footer)
	return b.String()
}

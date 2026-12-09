package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

const clipboardTimeout = 2 * time.Second

var (
	fencedCodeRe = regexp.MustCompile("(?s)```[a-zA-Z0-9_+-]*\\n(.*?)\\n```")
	ansiStripRe  = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	boxTopBotRe  = regexp.MustCompile(`^[╭╰][─\s]*[╮╯]?$`)
)

type textSelection struct {
	active    bool
	hasRange  bool
	startLine int
	startCol  int
	endLine   int
	endCol    int
	scrollDir int // -1 scrolling up, 0 idle, +1 scrolling down while dragging past edge
	scrollCol int
}

func (s textSelection) normalized() (l1, c1, l2, c2 int, ok bool) {
	if !s.hasRange {
		return 0, 0, 0, 0, false
	}
	l1, c1, l2, c2 = s.startLine, s.startCol, s.endLine, s.endCol
	if l1 > l2 || (l1 == l2 && c1 > c2) {
		l1, c1, l2, c2 = l2, c2, l1, c1
	}
	if l1 == l2 && c1 == c2 {
		return 0, 0, 0, 0, false
	}
	return l1, c1, l2, c2, true
}

func stripANSI(s string) string {
	return ansiStripRe.ReplaceAllString(s, "")
}

func cleanSelectionLine(s string) string {
	trimmed := strings.TrimSpace(s)
	if boxTopBotRe.MatchString(trimmed) {
		return ""
	}
	s = strings.TrimPrefix(s, "┃ ")
	s = strings.TrimPrefix(s, "│ ")
	s = strings.TrimSuffix(s, " │")
	return strings.TrimRight(s, " \t")
}

// extractViewportSelection extracts clean plain text (without ANSI escapes or
// outer box borders) from content for the given selection range.
func extractViewportSelection(content string, sel textSelection) string {
	l1, c1, l2, c2, ok := sel.normalized()
	if !ok || content == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if l1 >= len(lines) {
		return ""
	}
	var out []string
	for i := l1; i <= l2 && i < len(lines); i++ {
		plain := stripANSI(lines[i])
		runes := []rune(plain)
		from, to := 0, len(runes)
		switch {
		case l1 == l2:
			from = clamp(c1, 0, len(runes))
			to = clamp(c2, 0, len(runes))
		case i == l1:
			from = clamp(c1, 0, len(runes))
		case i == l2:
			to = clamp(c2, 0, len(runes))
		}
		if to < from {
			to = from
		}
		seg := cleanSelectionLine(string(runes[from:to]))
		out = append(out, seg)
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// highlightViewportSelection applies reverse-video highlight (\x1b[7m...\x1b[27m)
// to the selected rune range across visible viewport lines.
func highlightViewportSelection(vpView string, yOffset int, sel textSelection) string {
	l1, c1, l2, c2, ok := sel.normalized()
	if !ok || vpView == "" {
		return vpView
	}
	rows := strings.Split(vpView, "\n")
	for r, row := range rows {
		abs := yOffset + r
		if abs < l1 || abs > l2 {
			continue
		}
		fromCol, toCol := 0, math.MaxInt
		switch {
		case l1 == l2:
			fromCol, toCol = c1, c2
		case abs == l1:
			fromCol = c1
		case abs == l2:
			toCol = c2
		}
		if toCol <= fromCol {
			continue
		}
		rows[r] = highlightANSIString(row, fromCol, toCol)
	}
	return strings.Join(rows, "\n")
}

func highlightANSIString(s string, fromCol, toCol int) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	col := 0
	inSel := false
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			if loc := ansiStripRe.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
				seq := s[i : i+loc[1]]
				b.WriteString(seq)
				if inSel && seq == "\x1b[0m" {
					b.WriteString("\x1b[7m")
				}
				i += loc[1]
				continue
			}
		}
		rv, size := utf8.DecodeRuneInString(s[i:])
		if col == fromCol && !inSel {
			b.WriteString("\x1b[7m")
			inSel = true
		}
		if col == toCol && inSel {
			b.WriteString("\x1b[27m")
			inSel = false
		}
		b.WriteRune(rv)
		col++
		i += size
	}
	if inSel {
		b.WriteString("\x1b[27m")
	}
	return b.String()
}

// ExtractCopyTarget chooses the last fenced code block when mode is "" or
// "code" (falling back to full text if no code block exists), or full text
// when mode is "all".
func ExtractCopyTarget(resp, mode string) (content string, kind string) {
	trimmed := strings.TrimSpace(resp)
	if trimmed == "" {
		return "", ""
	}
	if strings.EqualFold(strings.TrimSpace(mode), "all") {
		return trimmed, "full response"
	}
	matches := fencedCodeRe.FindAllStringSubmatch(trimmed, -1)
	if len(matches) > 0 {
		return strings.TrimRight(matches[len(matches)-1][1], "\n"), "last code block"
	}
	return trimmed, "last response"
}

// BuildOSC52 returns an OSC 52 clipboard escape sequence (wrapped for tmux
// passthrough when inTmux is true).
func BuildOSC52(text string, inTmux bool) string {
	enc := base64.StdEncoding.EncodeToString([]byte(text))
	seq := fmt.Sprintf("\x1b]52;c;%s\x07", enc)
	return WrapTmuxDCS(seq, inTmux)
}

func clipboardCopyCandidates(goos string) [][]string {
	if goos == "darwin" {
		return [][]string{{"pbcopy"}}
	}
	return [][]string{
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
		{"pbcopy"},
	}
}

func clipboardImageCandidates(goos string) [][]string {
	if goos == "darwin" {
		return [][]string{{"pngpaste", "-"}}
	}
	return [][]string{
		{"wl-paste", "--type", "image/png"},
		{"xclip", "-selection", "clipboard", "-t", "image/png", "-o"},
		{"pngpaste", "-"},
	}
}

func clipboardTextCandidates(goos string) [][]string {
	if goos == "darwin" {
		return [][]string{{"pbpaste"}}
	}
	return [][]string{
		{"wl-paste", "--no-newline"},
		{"xclip", "-selection", "clipboard", "-o"},
		{"xsel", "--clipboard", "--output"},
		{"pbpaste"},
	}
}

func copyToSystemClipboard(text string) (string, error) {
	for _, args := range clipboardCopyCandidates(runtime.GOOS) {
		bin, err := exec.LookPath(args[0])
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
		cmd := exec.CommandContext(ctx, bin, args[1:]...)
		cmd.Stdin = strings.NewReader(text)
		err = cmd.Run()
		cancel()
		if err == nil {
			return args[0], nil
		}
	}
	return "", errors.New("pbcopy/wl-copy/xclip/xsel unavailable")
}

func isRemoteSSH() bool {
	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CLIENT") != ""
}

func (m *Model) copyTextToClipboard(text string) {
	if text == "" {
		return
	}
	inTmux := os.Getenv("TMUX") != ""
	emitTerminalSeq(m.termOut, BuildOSC52(text, inTmux))
	var err error
	remote := isRemoteSSH()
	if !remote {
		_, err = copyToSystemClipboard(text)
	}
	if remote || err != nil {
		m.setToast("Sent OSC 52 (use Alt+M or Shift+drag if paste fails)")
		return
	}
	m.setToast("Copied to clipboard")
}

func (m *Model) copyLastResponse(arg string) {
	text, kind := ExtractCopyTarget(m.currentLastAgentText(), arg)
	if text == "" {
		m.addInfo(orchestrator.LWarn, "No AI response to copy yet.")
		return
	}
	inTmux := os.Getenv("TMUX") != ""
	emitTerminalSeq(m.termOut, BuildOSC52(text, inTmux))
	if isRemoteSSH() {
		m.setToast("Sent OSC 52 (use Alt+M or Shift+drag if paste fails)")
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Sent %s (%d bytes) via OSC 52 (SSH session — use Alt+M or Shift+drag if terminal ignores OSC 52).", kind, len(text)))
		return
	}
	tool, err := copyToSystemClipboard(text)
	if err == nil {
		m.setToast("Copied to clipboard")
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Copied %s (%d bytes) via %s + OSC 52.", kind, len(text), tool))
		return
	}
	m.setToast("Sent OSC 52 (use Alt+M or Shift+drag if paste fails)")
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Sent %s (%d bytes) via OSC 52 (local clipboard: %v).", kind, len(text), err))
}

// readClipboardImage checks system clipboard utilities (Linux & macOS) for image/png data.
func readClipboardImage() ([]byte, bool) {
	for _, args := range clipboardImageCandidates(runtime.GOOS) {
		bin, err := exec.LookPath(args[0])
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
		cmd := exec.CommandContext(ctx, bin, args[1:]...)
		cmd.Stdin = nil
		var out bytes.Buffer
		cmd.Stdout = &out
		err = cmd.Run()
		cancel()
		if err == nil && out.Len() > 8 && bytes.HasPrefix(out.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
			return out.Bytes(), true
		}
	}
	return nil, false
}

func readClipboardText() (string, bool) {
	for _, args := range clipboardTextCandidates(runtime.GOOS) {
		bin, err := exec.LookPath(args[0])
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
		cmd := exec.CommandContext(ctx, bin, args[1:]...)
		cmd.Stdin = nil
		out, err := cmd.Output()
		cancel()
		if err == nil && len(out) > 0 {
			return string(out), true
		}
	}
	return "", false
}

func (m *Model) pasteClipboard() {
	if m.mode != modePrompt && m.mode != modeRevise && !m.goalWizardWantsText() {
		return
	}
	if img, ok := readClipboardImage(); ok {
		path, err := m.eng.SaveAttachment(".png", img)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ Failed to save clipboard image: "+err.Error())
			return
		}
		m.ta.InsertString("@" + path + " ")
		m.addInfo(orchestrator.LInfo, "🖼  Clipboard image saved → "+path)
		return
	}
	if txt, ok := readClipboardText(); ok {
		m.insertPastedText(txt)
		return
	}
	m.addInfo(orchestrator.LDim, "Clipboard is empty or pbpaste/wl-paste/xclip is unavailable.")
}

func (m *Model) insertPastedText(txt string) {
	if txt == "" {
		return
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n")
	m.ta.InsertString(norm)
	if m.mode == modePrompt {
		m.histIdx = -1
		m.updateAtPopup()
		m.updateSlashPopup()
		m.updateRevertPopup()
	}
	m.layout()
}

func defaultTermOut() io.Writer { return os.Stdout }

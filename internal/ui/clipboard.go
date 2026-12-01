package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"orbit/internal/orchestrator"
)

const clipboardTimeout = 2 * time.Second

var fencedCodeRe = regexp.MustCompile("(?s)```[a-zA-Z0-9_+-]*\\n(.*?)\\n```")

// ExtractCopyTarget chooses the last fenced code block when mode is "" or
// "code" (falling back to full text if no code block exists), or full text
// when mode is "all".
func ExtractCopyTarget(resp, mode string) (content string, kind string) {
	trimmed := strings.TrimSpace(resp)
	if trimmed == "" {
		return "", ""
	}
	if strings.EqualFold(strings.TrimSpace(mode), "all") {
		return trimmed, "respons penuh"
	}
	matches := fencedCodeRe.FindAllStringSubmatch(trimmed, -1)
	if len(matches) > 0 {
		return strings.TrimRight(matches[len(matches)-1][1], "\n"), "blok kode terakhir"
	}
	return trimmed, "respons terakhir"
}

// BuildOSC52 returns an OSC 52 clipboard escape sequence (wrapped for tmux
// passthrough when inTmux is true).
func BuildOSC52(text string, inTmux bool) string {
	enc := base64.StdEncoding.EncodeToString([]byte(text))
	seq := fmt.Sprintf("\x1b]52;c;%s\x07", enc)
	return WrapTmuxDCS(seq, inTmux)
}

func copyToSystemClipboard(text string) (string, error) {
	candidates := [][]string{
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
	}
	for _, args := range candidates {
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
	return "", errors.New("wl-copy/xclip/xsel tidak tersedia")
}

func (m *Model) copyLastResponse(arg string) {
	text, kind := ExtractCopyTarget(m.lastAgentText, arg)
	if text == "" {
		m.addInfo(orchestrator.LWarn, "Belum ada respons AI untuk disalin.")
		return
	}
	inTmux := os.Getenv("TMUX") != ""
	emitTerminalSeq(m.termOut, BuildOSC52(text, inTmux))
	tool, err := copyToSystemClipboard(text)
	if err == nil {
		m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Disalin %s (%d byte) via %s + OSC 52.", kind, len(text), tool))
		return
	}
	m.addInfo(orchestrator.LSuccess, fmt.Sprintf("✓ Dikirim %s (%d byte) via OSC 52 (clipboard lokal: %v).", kind, len(text), err))
}

// readClipboardImage checks Linux clipboard utilities for image/png data.
func readClipboardImage() ([]byte, bool) {
	candidates := [][]string{
		{"wl-paste", "--type", "image/png"},
		{"xclip", "-selection", "clipboard", "-t", "image/png", "-o"},
	}
	for _, args := range candidates {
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
	candidates := [][]string{
		{"wl-paste", "--no-newline"},
		{"xclip", "-selection", "clipboard", "-o"},
		{"xsel", "--clipboard", "--output"},
	}
	for _, args := range candidates {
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
	if m.mode != modePrompt && m.mode != modeRevise {
		return
	}
	if img, ok := readClipboardImage(); ok {
		path, err := m.eng.SaveAttachment(".png", img)
		if err != nil {
			m.addInfo(orchestrator.LError, "✗ Gagal menyimpan gambar clipboard: "+err.Error())
			return
		}
		m.ta.InsertString("@" + path + " ")
		m.addInfo(orchestrator.LInfo, "🖼  Gambar clipboard disimpan → "+path)
		return
	}
	if txt, ok := readClipboardText(); ok {
		m.ta.InsertString(txt)
		m.updateAtPopup()
		return
	}
	m.addInfo(orchestrator.LDim, "Clipboard kosong atau wl-paste/xclip tidak tersedia.")
}

func defaultTermOut() io.Writer { return os.Stdout }

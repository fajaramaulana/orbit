package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type geminiProvider struct{}

func init() {
	RegisterProvider(&geminiProvider{})
}

func (p *geminiProvider) Name() string        { return "gemini" }
func (p *geminiProvider) DisplayName() string { return "Gemini CLI (gemini)" }
func (p *geminiProvider) BinaryNames() []string {
	return []string{"gemini"}
}

func (p *geminiProvider) Capabilities() Capabilities {
	return Capabilities{
		Effort:       false,
		Mode:         false,
		Conversation: true,
		ListModels:   false,
		MCP:          false,
		SelfUpdate:   false,
		StreamJSON:   true,
		PrintTimeout: false,
		DisableSlash: false,
		Subagents:    false,
	}
}

func (p *geminiProvider) FindBinary() (string, error) {
	var fallbacks []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		fallbacks = append(fallbacks, filepath.Join(home, ".local", "bin", "gemini"))
	}
	fallbacks = append(fallbacks, "/usr/local/bin/gemini")
	return findBinaryInPaths("ORBIT_GEMINI_BIN", "gemini", fallbacks, p.ValidateBinary)
}

func (p *geminiProvider) ValidateBinary(bin string) error {
	return ValidateBinaryForProvider(p, bin)
}

func (p *geminiProvider) BuildArgs(o Options) []string {
	prompt := TruncateMiddle(o.Prompt, MaxPromptBytes)
	args := []string{"-p", prompt, "--output-format", "stream-json"}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Conversation != "" {
		args = append(args, "--resume", o.Conversation)
	}
	if o.SkipPermissions {
		args = append(args, "--yolo")
	}
	return append(args, o.ExtraArgs...)
}

func (p *geminiProvider) DefaultModels() (string, string, []string, []string) {
	return "gemini-2.5-pro", "gemini-2.5-flash",
		[]string{"gemini-2.5-pro", "gemini-2.5-flash"},
		[]string{"gemini-2.5-flash", "gemini-2.5-flash-lite"}
}

func (p *geminiProvider) ListModels(_ context.Context, _ string) ([][2]string, error) {
	return [][2]string{
		{"gemini-2.5-pro", "Gemini 2.5 Pro"},
		{"gemini-2.5-flash", "Gemini 2.5 Flash"},
		{"gemini-2.5-flash-lite", "Gemini 2.5 Flash-Lite"},
	}, nil
}

func (p *geminiProvider) RunMCP(_ context.Context, _ string, _ ...string) (string, error) {
	return "", errors.New("gemini provider does not support mcp subcommand via orbit")
}

func (p *geminiProvider) UpdateCLI(_ context.Context, _ string) (string, error) {
	return "", errors.New("gemini provider does not support self-update via orbit")
}

func (p *geminiProvider) ParseLine(line []byte) []Event {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	raw := string(trimmed)
	if trimmed[0] != '{' {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}

	var env struct {
		Type       flexString      `json:"type"`
		SessionID  flexString      `json:"session_id"`
		Role       flexString      `json:"role"`
		Content    flexString      `json:"content"`
		ToolName   flexString      `json:"tool_name"`
		Parameters optMap          `json:"parameters"`
		Status     flexString      `json:"status"`
		Output     json.RawMessage `json:"output"`
		Response   flexString      `json:"response"`
		Message    flexString      `json:"message"`
		Error      json.RawMessage `json:"error"`
		Stats      optObj[struct {
			TotalTokens  flexFloat `json:"total_tokens"`
			InputTokens  flexFloat `json:"input_tokens"`
			OutputTokens flexFloat `json:"output_tokens"`
			Cached       flexFloat `json:"cached"`
			DurationMS   flexFloat `json:"duration_ms"`
		}] `json:"stats"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}

	convID := string(env.SessionID)
	typ := strings.ToLower(string(env.Type))

	switch typ {
	case "init":
		return []Event{{Kind: KindInit, ConversationID: convID, Raw: raw}}

	case "message":
		if strings.EqualFold(string(env.Role), "user") {
			return nil
		}
		if env.Content != "" {
			return []Event{{
				Kind:           KindText,
				ConversationID: convID,
				Text:           string(env.Content),
				Raw:            raw,
			}}
		}
		return nil

	case "tool_use":
		name := firstNonEmpty(string(env.ToolName), "tool")
		return []Event{{
			Kind:           KindToolStart,
			ConversationID: convID,
			StepType:       "tool",
			State:          "ACTIVE",
			Tool: &ToolCall{
				Name:   name,
				Params: map[string]any(env.Parameters),
			},
			Raw: raw,
		}}

	case "tool_result":
		st := strings.ToUpper(string(env.Status))
		if st == "" {
			st = "DONE"
		}
		errTxt := rawErrText(env.Error)
		failed := failStates[st] || errTxt != ""
		outTxt := firstNonEmpty(rawAnyText(env.Output), errTxt)
		return []Event{{
			Kind:           KindToolEnd,
			ConversationID: convID,
			StepType:       "tool",
			State:          st,
			ErrorText:      errTxt,
			Tool: &ToolCall{
				Name:   firstNonEmpty(string(env.ToolName), "tool"),
				Output: outTxt,
				Failed: failed,
			},
			Raw: raw,
		}}

	case "result":
		st := strings.ToUpper(string(env.Status))
		if st == "" {
			st = "SUCCESS"
		}
		errTxt := rawErrText(env.Error)
		if errTxt != "" && st == "SUCCESS" {
			st = "ERROR"
		}
		var usage *Usage
		var dur float64
		if env.Stats.v != nil {
			in := int(env.Stats.v.InputTokens)
			outTok := int(env.Stats.v.OutputTokens)
			cache := int(env.Stats.v.Cached)
			tot := int(env.Stats.v.TotalTokens)
			if tot == 0 {
				tot = in + outTok + cache
			}
			usage = &Usage{
				InputTokens:     in,
				OutputTokens:    outTok,
				CacheReadTokens: cache,
				TotalTokens:     tot,
			}
			dur = float64(env.Stats.v.DurationMS) / 1000.0
		}
		return []Event{{
			Kind:           KindResult,
			ConversationID: convID,
			Status:         st,
			Response:       string(env.Response),
			ErrorText:      errTxt,
			Usage:          usage,
			Duration:       dur,
			Raw:            raw,
		}}

	case "error":
		txt := firstNonEmpty(rawErrText(env.Error), string(env.Message), raw)
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: txt, Raw: raw}}
	}

	if e := rawErrText(env.Error); e != "" {
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: e, Raw: raw}}
	}
	return []Event{{Kind: KindUnknown, ConversationID: convID, Raw: raw}}
}

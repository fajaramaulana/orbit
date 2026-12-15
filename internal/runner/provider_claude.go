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

type claudeProvider struct{}

func init() {
	RegisterProvider(&claudeProvider{})
}

func (p *claudeProvider) Name() string        { return "claude" }
func (p *claudeProvider) DisplayName() string { return "Claude Code (claude)" }
func (p *claudeProvider) BinaryNames() []string {
	return []string{"claude"}
}

func (p *claudeProvider) Capabilities() Capabilities {
	return Capabilities{
		Effort:       true,
		Mode:         true,
		Conversation: true,
		ListModels:   false,
		MCP:          true,
		SelfUpdate:   false,
		StreamJSON:   true,
		PrintTimeout: false,
		DisableSlash: false,
		Subagents:    true,
	}
}

func (p *claudeProvider) FindBinary() (string, error) {
	var fallbacks []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		fallbacks = append(fallbacks,
			filepath.Join(home, ".local", "bin", "claude"),
			filepath.Join(home, ".claude", "local", "claude"),
		)
	}
	fallbacks = append(fallbacks, "/usr/local/bin/claude")
	return findBinaryInPaths("ORBIT_CLAUDE_BIN", "claude", fallbacks, p.ValidateBinary)
}

func (p *claudeProvider) ValidateBinary(bin string) error {
	return ValidateBinaryForProvider(p, bin)
}

func claudePermissionMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		return ""
	case "accept-edits", "acceptedits":
		return "acceptEdits"
	case "auto":
		return "bypassPermissions"
	case "plan":
		return "plan"
	default:
		return mode
	}
}

func (p *claudeProvider) BuildArgs(o Options) []string {
	prompt := TruncateMiddle(o.Prompt, MaxPromptBytes)
	args := []string{"-p", prompt, "--output-format", "stream-json", "--verbose"}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	if pm := claudePermissionMode(o.Mode); pm != "" {
		args = append(args, "--permission-mode", pm)
	}
	if o.Conversation != "" {
		args = append(args, "--resume", o.Conversation)
	}
	if o.SkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	return append(args, o.ExtraArgs...)
}

func (p *claudeProvider) DefaultModels() (string, string, []string, []string) {
	return "claude-opus-4-6", "claude-sonnet-4-6",
		[]string{"claude-opus-4-6", "claude-sonnet-4-6"},
		[]string{"claude-sonnet-4-6", "claude-haiku-4-5"}
}

func (p *claudeProvider) ListModels(_ context.Context, _ string) ([][2]string, error) {
	return [][2]string{
		{"claude-opus-4-6", "Claude Opus 4.6"},
		{"claude-sonnet-4-6", "Claude Sonnet 4.6"},
		{"claude-haiku-4-5", "Claude Haiku 4.5"},
		{"opus", "Claude Opus (latest alias)"},
		{"sonnet", "Claude Sonnet (latest alias)"},
		{"haiku", "Claude Haiku (latest alias)"},
	}, nil
}

func (p *claudeProvider) RunMCP(ctx context.Context, bin string, args ...string) (string, error) {
	return runSubcommandMCP(ctx, p, bin, args...)
}

func (p *claudeProvider) UpdateCLI(_ context.Context, _ string) (string, error) {
	return "", errors.New("claude provider does not support self-update via orbit")
}

func (p *claudeProvider) ParseLine(line []byte) []Event {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	raw := string(trimmed)
	if trimmed[0] != '{' {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}

	var env struct {
		Type       flexString `json:"type"`
		Subtype    flexString `json:"subtype"`
		SessionID  flexString `json:"session_id"`
		IsError    bool       `json:"is_error"`
		Result     flexString `json:"result"`
		DurationMS flexFloat  `json:"duration_ms"`
		Message    optObj[struct {
			Content []struct {
				Type      flexString      `json:"type"`
				Text      flexString      `json:"text"`
				Name      flexString      `json:"name"`
				Input     optMap          `json:"input"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
				ToolUseID flexString      `json:"tool_use_id"`
			} `json:"content"`
		}] `json:"message"`
		Delta optObj[struct {
			Type flexString `json:"type"`
			Text flexString `json:"text"`
		}] `json:"delta"`
		Usage optObj[struct {
			InputTokens          flexFloat `json:"input_tokens"`
			OutputTokens         flexFloat `json:"output_tokens"`
			CacheReadInputTokens flexFloat `json:"cache_read_input_tokens"`
			CacheReadTokens      flexFloat `json:"cache_read_tokens"`
		}] `json:"usage"`
		Error json.RawMessage `json:"error"`
	}

	if err := json.Unmarshal(trimmed, &env); err != nil {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}

	convID := string(env.SessionID)
	typ := strings.ToLower(string(env.Type))

	switch typ {
	case "system":
		if strings.EqualFold(string(env.Subtype), "init") || convID != "" {
			return []Event{{Kind: KindInit, ConversationID: convID, Raw: raw}}
		}
		return []Event{{Kind: KindUnknown, ConversationID: convID, Raw: raw}}

	case "assistant":
		if env.Message.v == nil {
			return nil
		}
		var out []Event
		for _, blk := range env.Message.v.Content {
			switch strings.ToLower(string(blk.Type)) {
			case "text":
				if blk.Text != "" {
					out = append(out, Event{
						Kind:           KindText,
						ConversationID: convID,
						Text:           string(blk.Text),
						Raw:            raw,
					})
				}
			case "tool_use":
				name := firstNonEmpty(string(blk.Name), "tool")
				out = append(out, Event{
					Kind:           KindToolStart,
					ConversationID: convID,
					StepType:       "tool",
					State:          "ACTIVE",
					Tool: &ToolCall{
						Name:   name,
						Params: map[string]any(blk.Input),
					},
					Raw: raw,
				})
			}
		}
		return out

	case "user":
		if env.Message.v == nil {
			return nil
		}
		var out []Event
		for _, blk := range env.Message.v.Content {
			if strings.EqualFold(string(blk.Type), "tool_result") {
				txt := rawAnyText(blk.Content)
				state := "DONE"
				if blk.IsError {
					state = "ERROR"
				}
				out = append(out, Event{
					Kind:           KindToolEnd,
					ConversationID: convID,
					StepType:       "tool",
					State:          state,
					Tool: &ToolCall{
						Name:   "tool",
						Output: txt,
						Failed: blk.IsError,
					},
					Raw: raw,
				})
			}
		}
		return out

	case "content_block_delta":
		if env.Delta.v != nil && env.Delta.v.Text != "" {
			return []Event{{
				Kind:           KindText,
				ConversationID: convID,
				Text:           string(env.Delta.v.Text),
				Raw:            raw,
			}}
		}
		return nil

	case "result":
		status := "SUCCESS"
		errTxt := rawErrText(env.Error)
		if env.IsError || errTxt != "" {
			status = "ERROR"
			if errTxt == "" {
				errTxt = string(env.Result)
			}
		}
		var usage *Usage
		if env.Usage.v != nil {
			in := int(env.Usage.v.InputTokens)
			outTok := int(env.Usage.v.OutputTokens)
			cache := int(env.Usage.v.CacheReadInputTokens)
			if cache == 0 {
				cache = int(env.Usage.v.CacheReadTokens)
			}
			usage = &Usage{
				InputTokens:     in,
				OutputTokens:    outTok,
				CacheReadTokens: cache,
				TotalTokens:     in + outTok + cache,
			}
		}
		return []Event{{
			Kind:           KindResult,
			ConversationID: convID,
			Status:         status,
			Response:       string(env.Result),
			ErrorText:      errTxt,
			Usage:          usage,
			Duration:       float64(env.DurationMS) / 1000.0,
			Raw:            raw,
		}}

	case "error":
		txt := firstNonEmpty(rawErrText(env.Error), string(env.Result), raw)
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: txt, Raw: raw}}
	}

	if e := rawErrText(env.Error); e != "" {
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: e, Raw: raw}}
	}
	return []Event{{Kind: KindUnknown, ConversationID: convID, Raw: raw}}
}

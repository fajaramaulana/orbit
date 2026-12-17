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

type codexProvider struct{}

func init() {
	RegisterProvider(&codexProvider{})
}

func (p *codexProvider) Name() string        { return "codex" }
func (p *codexProvider) DisplayName() string { return "OpenAI Codex (codex)" }
func (p *codexProvider) BinaryNames() []string {
	return []string{"codex"}
}

func (p *codexProvider) Capabilities() Capabilities {
	return Capabilities{
		Effort:       true,
		Mode:         true,
		Conversation: false,
		ListModels:   false,
		MCP:          true,
		SelfUpdate:   false,
		StreamJSON:   true,
		PrintTimeout: false,
		DisableSlash: false,
		Subagents:    false,
	}
}

func (p *codexProvider) FindBinary() (string, error) {
	var fallbacks []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		fallbacks = append(fallbacks, filepath.Join(home, ".local", "bin", "codex"))
	}
	fallbacks = append(fallbacks, "/usr/local/bin/codex")
	return findBinaryInPaths("ORBIT_CODEX_BIN", "codex", fallbacks, p.ValidateBinary)
}

func (p *codexProvider) ValidateBinary(bin string) error {
	return ValidateBinaryForProvider(p, bin)
}

func (p *codexProvider) BuildArgs(o Options) []string {
	prompt := TruncateMiddle(o.Prompt, MaxPromptBytes)
	args := []string{"exec", "--json"}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+o.Effort)
	}
	mode := strings.ToLower(strings.TrimSpace(o.Mode))
	switch {
	case mode == "plan":
		args = append(args, "--sandbox", "read-only")
	case o.SkipPermissions:
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	case mode == "accept-edits" || mode == "auto":
		args = append(args, "--sandbox", "workspace-write")
	}
	args = append(args, o.ExtraArgs...)
	return append(args, "--", prompt)
}

func (p *codexProvider) DefaultModels() (string, string, []string, []string) {
	return "gpt-5.4", "gpt-5.4-mini",
		[]string{"gpt-5.4", "o3"},
		[]string{"gpt-5.4-mini", "o4-mini"}
}

func (p *codexProvider) ListModels(_ context.Context, _ string) ([][2]string, error) {
	return [][2]string{
		{"gpt-5.4", "GPT-5.4"},
		{"gpt-5.4-mini", "GPT-5.4 Mini"},
		{"o3", "OpenAI o3"},
		{"o4-mini", "OpenAI o4-mini"},
	}, nil
}

func (p *codexProvider) RunMCP(ctx context.Context, bin string, args ...string) (string, error) {
	return runSubcommandMCP(ctx, p, bin, args...)
}

func (p *codexProvider) UpdateCLI(_ context.Context, _ string) (string, error) {
	return "", errors.New("codex provider does not support self-update via orbit")
}

func (p *codexProvider) ParseLine(line []byte) []Event {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	raw := string(trimmed)
	if trimmed[0] != '{' {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}

	var env struct {
		Type     flexString      `json:"type"`
		ThreadID flexString      `json:"thread_id"`
		Message  flexString      `json:"message"`
		Error    json.RawMessage `json:"error"`
		Item     optObj[struct {
			ID               flexString      `json:"id"`
			Type             flexString      `json:"type"`
			Text             flexString      `json:"text"`
			Command          flexString      `json:"command"`
			Tool             flexString      `json:"tool"`
			Server           flexString      `json:"server"`
			Status           flexString      `json:"status"`
			AggregatedOutput flexString      `json:"aggregated_output"`
			ExitCode         *int            `json:"exit_code"`
			Arguments        optMap          `json:"arguments"`
			Error            json.RawMessage `json:"error"`
		}] `json:"item"`
		Usage optObj[struct {
			InputTokens       flexFloat `json:"input_tokens"`
			CachedInputTokens flexFloat `json:"cached_input_tokens"`
			OutputTokens      flexFloat `json:"output_tokens"`
		}] `json:"usage"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}

	typ := strings.ToLower(string(env.Type))
	switch typ {
	case "thread.started":
		return []Event{{Kind: KindInit, ConversationID: string(env.ThreadID), Raw: raw}}

	case "item.started":
		if env.Item.v == nil {
			return nil
		}
		it := env.Item.v
		itType := strings.ToLower(string(it.Type))
		if itType == "agent_message" || itType == "reasoning" {
			return nil
		}
		name := firstNonEmpty(string(it.Tool), itType, "tool")
		params := map[string]any(it.Arguments)
		if params == nil && it.Command != "" {
			params = map[string]any{"command": string(it.Command)}
		}
		return []Event{{
			Kind:     KindToolStart,
			StepType: "tool",
			State:    "ACTIVE",
			Tool: &ToolCall{
				Name:   name,
				Params: params,
			},
			Raw: raw,
		}}

	case "item.completed":
		if env.Item.v == nil {
			return nil
		}
		it := env.Item.v
		itType := strings.ToLower(string(it.Type))
		if itType == "agent_message" {
			var out []Event
			if it.Text != "" {
				out = append(out, Event{
					Kind:     KindText,
					StepType: "agent_response",
					Text:     string(it.Text),
					Raw:      raw,
				})
			}
			out = append(out, Event{
				Kind:     KindStepDone,
				StepType: "agent_response",
				State:    "DONE",
				Raw:      raw,
			})
			return out
		}
		if itType == "reasoning" {
			return nil
		}
		name := firstNonEmpty(string(it.Tool), itType, "tool")
		params := map[string]any(it.Arguments)
		if params == nil && it.Command != "" {
			params = map[string]any{"command": string(it.Command)}
		}
		errTxt := rawErrText(it.Error)
		failed := strings.EqualFold(string(it.Status), "failed") ||
			(it.ExitCode != nil && *it.ExitCode != 0) ||
			errTxt != ""
		state := "DONE"
		if failed {
			state = "ERROR"
		}
		output := firstNonEmpty(string(it.AggregatedOutput), errTxt)
		return []Event{{
			Kind:      KindToolEnd,
			StepType:  "tool",
			State:     state,
			ErrorText: errTxt,
			Tool: &ToolCall{
				Name:   name,
				Params: params,
				Output: output,
				Failed: failed,
			},
			Raw: raw,
		}}

	case "turn.completed":
		var usage *Usage
		if env.Usage.v != nil {
			in := int(env.Usage.v.InputTokens)
			cache := int(env.Usage.v.CachedInputTokens)
			outTok := int(env.Usage.v.OutputTokens)
			usage = &Usage{
				InputTokens:     in,
				OutputTokens:    outTok,
				CacheReadTokens: cache,
				TotalTokens:     in + outTok + cache,
			}
		}
		return []Event{{
			Kind:   KindResult,
			Status: "SUCCESS",
			Usage:  usage,
			Raw:    raw,
		}}

	case "turn.failed":
		errTxt := firstNonEmpty(rawErrText(env.Error), string(env.Message), "codex turn failed")
		return []Event{{
			Kind:      KindResult,
			Status:    "ERROR",
			ErrorText: errTxt,
			Raw:       raw,
		}}

	case "error":
		errTxt := firstNonEmpty(rawErrText(env.Error), string(env.Message), raw)
		return []Event{{
			Kind:      KindError,
			ErrorText: errTxt,
			Raw:       raw,
		}}
	}

	if e := rawErrText(env.Error); e != "" {
		return []Event{{Kind: KindError, ErrorText: e, Raw: raw}}
	}
	return []Event{{Kind: KindUnknown, Raw: raw}}
}

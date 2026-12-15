package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Schema observed from `agy -p ... --output-format stream-json` (one JSON
// object per line):
//
//	{"event":"init","conversation_id":"…","init":{"cwd":"…","tools":[…],"permission_mode":"…"}}
//	{"event":"step_update","step_update":{"conversation_id":"…","step_index":1,
//	    "state":"ACTIVE|DONE","step_type":"user_input|agent_response|tool",
//	    "text_delta":"…","tool_name":"run_command",
//	    "tool_info":{"name":"…","parameters":{…},"output":"…"},
//	    "duration_seconds":1.2,"usage":{…}}}
//	{"event":"result","result":{"conversation_id":"…","status":"SUCCESS",
//	    "response":"…","duration_seconds":3.5,"num_turns":1,"usage":{…}}}
//
// The parser below uses tolerant envelope structs so that unknown fields,
// missing fields or type drift in future agy versions never break the stream.

// Kind classifies a parsed event.
type Kind string

const (
	KindInit      Kind = "init"
	KindText      Kind = "text"       // assistant markdown delta
	KindToolStart Kind = "tool_start" // tool step became ACTIVE
	KindToolEnd   Kind = "tool_end"   // tool step DONE / failed
	KindStepDone  Kind = "step_done"  // agent_response step finished
	KindResult    Kind = "result"     // final turn result
	KindError     Kind = "error"      // explicit error event
	KindStderr    Kind = "stderr"     // a line from agy's stderr
	KindUnknown   Kind = "unknown"    // valid JSON, unrecognised shape
	KindNonJSON   Kind = "non_json"   // stdout line that is not JSON
)

// Usage holds token accounting reported by agy.
type Usage struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ThinkingTokens  int `json:"thinking_tokens"`
	CacheReadTokens int `json:"cache_read_tokens"`
	TotalTokens     int `json:"total_tokens"`
}

// ToolCall describes a tool step.
type ToolCall struct {
	Name     string
	Params   map[string]any
	Output   string
	Failed   bool
	Duration float64
}

// SubagentCall describes a subagent invocation detected inside an agy tool step.
type SubagentCall struct {
	Role  string
	Model string
	Task  string
}

// AsSubagent inspects a ToolCall and reports whether it represents a subagent
// delegation (such as invoke_subagent, subagent, task, or agent).
func (t *ToolCall) AsSubagent(parentModel string) (SubagentCall, bool) {
	if t == nil {
		return SubagentCall{}, false
	}
	low := strings.ToLower(strings.TrimSpace(t.Name))
	if !strings.Contains(low, "subagent") && low != "task" && low != "agent" && low != "spawn_agent" {
		return SubagentCall{}, false
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := t.Params[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	role := pick("Role", "role", "TypeName", "type", "agent", "name")
	if role == "" {
		role = t.Name
	}
	model := pick("Model", "model")
	if model == "" || strings.EqualFold(model, "inherit") {
		model = parentModel
	}
	task := oneLine(pick("Prompt", "prompt", "Task", "task", "Description", "description"))
	return SubagentCall{Role: role, Model: model, Task: task}, true
}

// Summary returns a compact one-line description of the call arguments.
func (t *ToolCall) Summary() string {
	if t == nil {
		return ""
	}
	for _, k := range []string{"CommandLine", "Command", "command", "Path", "AbsolutePath",
		"TargetFile", "File", "file_path", "path", "DirectoryPath", "SearchPath",
		"Query", "query", "Pattern", "pattern", "Url", "URL", "url"} {
		if v, ok := t.Params[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				return oneLine(s)
			}
		}
	}
	if len(t.Params) > 0 {
		keys := make([]string, 0, len(t.Params))
		for k := range t.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s, ok := t.Params[k].(string); ok && s != "" {
				return oneLine(s)
			}
		}
	}
	return ""
}

// Event is the normalised form of one NDJSON line (or one stderr line).
type Event struct {
	Kind           Kind
	ConversationID string
	StepIndex      int
	StepType       string
	State          string
	Text           string
	Tool           *ToolCall
	Status         string
	Response       string
	ErrorText      string
	Usage          *Usage
	Duration       float64
	Raw            string
}

var failStates = map[string]bool{
	"ERROR": true, "ERRORED": true, "FAILED": true, "FAILURE": true,
	"CANCELED": true, "CANCELLED": true, "ABORTED": true, "REJECTED": true,
	"DENIED": true, "TIMEOUT": true,
}

// ParseLine converts one agy stdout line into zero or more events.
// It never returns an error: malformed input becomes KindNonJSON.
func ParseLine(line []byte) []Event {
	return parseAgyLine(line)
}

func parseAgyLine(line []byte) []Event {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	raw := string(trimmed)
	if trimmed[0] != '{' {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}
	var env rawEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return []Event{{Kind: KindNonJSON, Text: raw, Raw: raw}}
	}
	ev := string(env.Event)
	if ev == "" {
		ev = string(env.Type)
	}
	convID := string(env.ConversationID)

	switch ev {
	case "init":
		if convID == "" && env.Init.v != nil {
			convID = string(env.Init.v.ConversationID)
		}
		return []Event{{Kind: KindInit, ConversationID: convID, Raw: raw}}

	case "step_update", "step":
		su := env.StepUpdate.v
		if su == nil {
			su = env.Step.v
		}
		if su == nil {
			var flat rawStep
			if err := json.Unmarshal(trimmed, &flat); err == nil {
				su = &flat
			}
		}
		if su == nil {
			return nil
		}
		return parseStep(su, convID, raw)

	case "result", "final":
		r := env.Result.v
		if r == nil {
			var flat rawResult
			if err := json.Unmarshal(trimmed, &flat); err == nil {
				r = &flat
			}
		}
		if r == nil {
			r = &rawResult{}
		}
		e := Event{
			Kind:           KindResult,
			ConversationID: firstNonEmpty(string(r.ConversationID), convID),
			Status:         string(r.Status),
			Response:       string(r.Response),
			ErrorText:      firstNonEmpty(rawErrText(r.Error), string(r.ErrorMessage), rawErrText(env.Error)),
			Usage:          r.Usage.v.toUsage(),
			Duration:       float64(r.DurationSeconds),
			Raw:            raw,
		}
		return []Event{e}

	case "error":
		txt := firstNonEmpty(rawErrText(env.Error), string(env.Message), raw)
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: txt, Raw: raw}}
	}

	if e := rawErrText(env.Error); e != "" {
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: e, Raw: raw}}
	}
	return []Event{{Kind: KindUnknown, ConversationID: convID, Raw: raw}}
}

func parseStep(su *rawStep, convID, raw string) []Event {
	base := Event{
		ConversationID: firstNonEmpty(string(su.ConversationID), convID),
		StepIndex:      int(su.StepIndex),
		StepType:       string(su.StepType),
		State:          strings.ToUpper(string(su.State)),
		Duration:       float64(su.DurationSeconds),
		Usage:          su.Usage.v.toUsage(),
		Raw:            raw,
	}
	stepErr := firstNonEmpty(rawErrText(su.Error), string(su.ErrorMessage))
	toolName := string(su.ToolName)
	ti := su.ToolInfo.v
	isTool := base.StepType == "tool" || toolName != "" || ti != nil

	var out []Event
	if isTool && base.StepType != "agent_response" {
		var tiName, tiOutput, tiErr string
		var tiParams map[string]any
		if ti != nil {
			tiName = string(ti.Name)
			tiParams = map[string]any(ti.Parameters)
			tiOutput = rawAnyText(ti.Output)
			tiErr = rawErrText(ti.Error)
		}
		tc := &ToolCall{
			Name:     firstNonEmpty(toolName, tiName, "tool"),
			Params:   tiParams,
			Output:   tiOutput,
			Duration: base.Duration,
		}
		tErr := firstNonEmpty(stepErr, tiErr)
		if failStates[base.State] || tErr != "" {
			tc.Failed = true
			if tErr != "" && tc.Output == "" {
				tc.Output = tErr
			}
		}
		e := base
		e.Tool = tc
		e.ErrorText = tErr
		switch base.State {
		case "ACTIVE", "RUNNING", "PENDING", "STARTED":
			e.Kind = KindToolStart
		default:
			e.Kind = KindToolEnd
		}
		return append(out, e)
	}

	if d := string(su.TextDelta); d != "" {
		e := base
		e.Kind = KindText
		e.Text = d
		out = append(out, e)
	}
	if base.StepType == "agent_response" && (base.State == "DONE" || failStates[base.State]) {
		e := base
		e.Kind = KindStepDone
		e.ErrorText = stepErr
		out = append(out, e)
	} else if stepErr != "" {
		e := base
		e.Kind = KindError
		e.ErrorText = stepErr
		out = append(out, e)
	}
	return out
}

// ---- tolerant envelope structs ------------------------------------------

// optObj decodes a JSON object into *T and silently ignores non-object tokens
// (strings, numbers, arrays, booleans, null) so schema type-drift never breaks
// event parsing.
type optObj[T any] struct {
	v *T
}

func (o *optObj[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		o.v = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.v = &v
	return nil
}

// optMap decodes a JSON object into map[string]any and ignores non-object tokens.
type optMap map[string]any

func (m *optMap) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		*m = nil
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return err
	}
	*m = out
	return nil
}

type rawEnvelope struct {
	Event          flexString        `json:"event"`
	Type           flexString        `json:"type"`
	ConversationID flexString        `json:"conversation_id"`
	Init           optObj[rawInit]   `json:"init"`
	StepUpdate     optObj[rawStep]   `json:"step_update"`
	Step           optObj[rawStep]   `json:"step"`
	Result         optObj[rawResult] `json:"result"`
	Error          json.RawMessage   `json:"error"`
	Message        flexString        `json:"message"`
}

type rawInit struct {
	ConversationID flexString `json:"conversation_id"`
}

type rawStep struct {
	ConversationID  flexString          `json:"conversation_id"`
	StepIndex       flexFloat           `json:"step_index"`
	StepType        flexString          `json:"step_type"`
	State           flexString          `json:"state"`
	TextDelta       flexString          `json:"text_delta"`
	ToolName        flexString          `json:"tool_name"`
	ToolInfo        optObj[rawToolInfo] `json:"tool_info"`
	DurationSeconds flexFloat           `json:"duration_seconds"`
	Usage           optObj[rawUsage]    `json:"usage"`
	Error           json.RawMessage     `json:"error"`
	ErrorMessage    flexString          `json:"error_message"`
}

type rawToolInfo struct {
	Name       flexString      `json:"name"`
	Parameters optMap          `json:"parameters"`
	Output     json.RawMessage `json:"output"`
	Error      json.RawMessage `json:"error"`
}

type rawResult struct {
	ConversationID  flexString       `json:"conversation_id"`
	Status          flexString       `json:"status"`
	Response        flexString       `json:"response"`
	DurationSeconds flexFloat        `json:"duration_seconds"`
	Usage           optObj[rawUsage] `json:"usage"`
	Error           json.RawMessage  `json:"error"`
	ErrorMessage    flexString       `json:"error_message"`
}

type rawUsage struct {
	InputTokens     flexFloat `json:"input_tokens"`
	OutputTokens    flexFloat `json:"output_tokens"`
	ThinkingTokens  flexFloat `json:"thinking_tokens"`
	CacheReadTokens flexFloat `json:"cache_read_tokens"`
	TotalTokens     flexFloat `json:"total_tokens"`
}

func (u *rawUsage) toUsage() *Usage {
	if u == nil {
		return nil
	}
	return &Usage{
		InputTokens:     int(u.InputTokens),
		OutputTokens:    int(u.OutputTokens),
		ThinkingTokens:  int(u.ThinkingTokens),
		CacheReadTokens: int(u.CacheReadTokens),
		TotalTokens:     int(u.TotalTokens),
	}
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = ""
		return nil
	}
	switch b[0] {
	case '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
	case 't', 'f':
		var bv bool
		if err := json.Unmarshal(b, &bv); err == nil {
			if bv {
				*f = "true"
			} else {
				*f = "false"
			}
		}
	case '{', '[':
		*f = ""
	default:
		var n float64
		if err := json.Unmarshal(b, &n); err == nil {
			*f = flexString(strconv.FormatFloat(n, 'g', -1, 64))
		}
	}
	return nil
}

type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err == nil {
			var v float64
			if _, err := fmt.Sscanf(s, "%g", &v); err == nil {
				*f = flexFloat(v)
			}
		}
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err == nil {
		*f = flexFloat(v)
	}
	return nil
}

func rawErrText(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return ""
	}
	switch b[0] {
	case '"':
		var s string
		if err := json.Unmarshal(b, &s); err == nil {
			return s
		}
		return string(b)
	case '{':
		var obj struct {
			Message flexString `json:"message"`
			Error   flexString `json:"error"`
			Detail  flexString `json:"detail"`
			Code    flexString `json:"code"`
		}
		if err := json.Unmarshal(b, &obj); err == nil {
			if s := firstNonEmpty(string(obj.Message), string(obj.Error), string(obj.Detail)); s != "" {
				if obj.Code != "" {
					return string(obj.Code) + ": " + s
				}
				return s
			}
		}
		return string(b)
	case 't':
		return "error"
	case 'f':
		return ""
	default:
		return string(b)
	}
}

func rawAnyText(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return ""
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err == nil {
			return s
		}
	}
	return string(b)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ⏎ ")
	return strings.TrimSpace(s)
}

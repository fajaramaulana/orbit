package runner

import (
	"encoding/json"
	"fmt"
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
// The parser below is deliberately map-based so that unknown fields, missing
// fields or type drift in future agy versions never break the stream.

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
	for _, v := range t.Params {
		if s, ok := v.(string); ok && s != "" {
			return oneLine(s)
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

// ParseLine converts one stdout line into zero or more events.
// It never returns an error: malformed input becomes KindNonJSON.
func ParseLine(line []byte) []Event {
	s := strings.TrimSpace(string(line))
	if s == "" {
		return nil
	}
	if !strings.HasPrefix(s, "{") {
		return []Event{{Kind: KindNonJSON, Text: s, Raw: s}}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return []Event{{Kind: KindNonJSON, Text: s, Raw: s}}
	}
	ev := str(m, "event")
	if ev == "" {
		ev = str(m, "type")
	}
	convID := str(m, "conversation_id")

	switch ev {
	case "init":
		if convID == "" {
			convID = str(obj(m, "init"), "conversation_id")
		}
		return []Event{{Kind: KindInit, ConversationID: convID, Raw: s}}

	case "step_update", "step":
		su := obj(m, "step_update")
		if su == nil {
			su = obj(m, "step")
		}
		if su == nil {
			su = m
		}
		return parseStep(su, convID, s)

	case "result", "final":
		r := obj(m, "result")
		if r == nil {
			r = m
		}
		e := Event{
			Kind:           KindResult,
			ConversationID: firstNonEmpty(str(r, "conversation_id"), convID),
			Status:         str(r, "status"),
			Response:       str(r, "response"),
			ErrorText:      firstNonEmpty(errText(r["error"]), str(r, "error_message"), errText(m["error"])),
			Usage:          usage(r),
			Duration:       num(r, "duration_seconds"),
			Raw:            s,
		}
		return []Event{e}

	case "error":
		txt := firstNonEmpty(errText(m["error"]), str(m, "message"), s)
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: txt, Raw: s}}
	}

	if e := errText(m["error"]); e != "" {
		return []Event{{Kind: KindError, ConversationID: convID, ErrorText: e, Raw: s}}
	}
	return []Event{{Kind: KindUnknown, ConversationID: convID, Raw: s}}
}

func parseStep(su map[string]any, convID, raw string) []Event {
	base := Event{
		ConversationID: firstNonEmpty(str(su, "conversation_id"), convID),
		StepIndex:      int(num(su, "step_index")),
		StepType:       str(su, "step_type"),
		State:          strings.ToUpper(str(su, "state")),
		Duration:       num(su, "duration_seconds"),
		Usage:          usage(su),
		Raw:            raw,
	}
	stepErr := firstNonEmpty(errText(su["error"]), str(su, "error_message"))
	toolName := str(su, "tool_name")
	ti := obj(su, "tool_info")
	isTool := base.StepType == "tool" || toolName != "" || ti != nil

	var out []Event
	if isTool && base.StepType != "agent_response" {
		tc := &ToolCall{
			Name:     firstNonEmpty(toolName, str(ti, "name"), "tool"),
			Params:   obj(ti, "parameters"),
			Output:   anyText(ti["output"]),
			Duration: base.Duration,
		}
		tErr := firstNonEmpty(stepErr, errText(ti["error"]))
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

	if d := str(su, "text_delta"); d != "" {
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

// ---- tolerant accessors -------------------------------------------------

func obj(m map[string]any, k string) map[string]any {
	if m == nil {
		return nil
	}
	if v, ok := m[k].(map[string]any); ok {
		return v
	}
	return nil
}

func str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%v", v)
	case bool:
		return fmt.Sprintf("%v", v)
	}
	return ""
}

func num(m map[string]any, k string) float64 {
	if m == nil {
		return 0
	}
	switch v := m[k].(type) {
	case float64:
		return v
	case string:
		var f float64
		_, _ = fmt.Sscanf(v, "%g", &f)
		return f
	}
	return 0
}

func usage(m map[string]any) *Usage {
	u := obj(m, "usage")
	if u == nil {
		return nil
	}
	return &Usage{
		InputTokens:     int(num(u, "input_tokens")),
		OutputTokens:    int(num(u, "output_tokens")),
		ThinkingTokens:  int(num(u, "thinking_tokens")),
		CacheReadTokens: int(num(u, "cache_read_tokens")),
		TotalTokens:     int(num(u, "total_tokens")),
	}
}

func errText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case map[string]any:
		if s := firstNonEmpty(str(t, "message"), str(t, "error"), str(t, "detail")); s != "" {
			if c := str(t, "code"); c != "" {
				return c + ": " + s
			}
			return s
		}
		b, _ := json.Marshal(t)
		return string(b)
	case bool:
		if t {
			return "error"
		}
		return ""
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

func anyText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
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

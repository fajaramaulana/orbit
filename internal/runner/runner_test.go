package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func parseFile(t *testing.T, name string) []Event {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			t.Errorf("close testdata %s: %v", name, cerr)
		}
	}()
	var evs []Event
	br := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			evs = append(evs, ParseLine(line)...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
	}
	return evs
}

func TestParseSimpleCapture(t *testing.T) {
	evs := parseFile(t, "simple.ndjson")
	var kinds []Kind
	var text string
	var res *Event
	for i := range evs {
		kinds = append(kinds, evs[i].Kind)
		if evs[i].Kind == KindText {
			text += evs[i].Text
		}
		if evs[i].Kind == KindResult {
			res = &evs[i]
		}
	}
	if kinds[0] != KindInit || evs[0].ConversationID == "" {
		t.Fatalf("first event should be init with conversation id, got %+v", evs[0])
	}
	if text != "OK\n" {
		t.Fatalf("text = %q", text)
	}
	if res == nil || res.Status != "SUCCESS" || res.Response != "OK\n" || res.Usage == nil || res.Usage.TotalTokens != 11869 {
		t.Fatalf("bad result: %+v", res)
	}
}

func TestParseToolCapture(t *testing.T) {
	evs := parseFile(t, "tools.ndjson")
	starts, ends := 0, 0
	var names []string
	for _, e := range evs {
		switch e.Kind {
		case KindToolStart:
			starts++
			names = append(names, e.Tool.Name)
		case KindToolEnd:
			ends++
			if e.Tool.Failed {
				t.Fatalf("tool unexpectedly failed: %+v", e.Tool)
			}
		case KindUnknown, KindNonJSON:
			t.Fatalf("unexpected kind %s: %s", e.Kind, e.Raw)
		}
	}
	if starts != 3 || ends != 3 {
		t.Fatalf("starts=%d ends=%d", starts, ends)
	}
	if strings.Join(names, ",") != "read_file,run_command,write_file" {
		t.Fatalf("names = %v", names)
	}
	// summary extraction
	for _, e := range evs {
		if e.Kind == KindToolStart && e.Tool.Name == "run_command" && e.Tool.Summary() != "ls -la" {
			t.Fatalf("summary = %q", e.Tool.Summary())
		}
	}
}

func TestParseDefensive(t *testing.T) {
	cases := map[string]Kind{
		`not json at all`:                 KindNonJSON,
		`{broken`:                         KindNonJSON,
		`{"event":"something_new","x":1}`: KindUnknown,
		`{"event":"error","error":{"code":429,"message":"RESOURCE_EXHAUSTED"}}`:                                                                KindError,
		`{"event":"step_update","step_update":{"step_index":"7","state":"ERROR","step_type":"tool","tool_name":"run_command","error":"boom"}}`: KindToolEnd,
	}
	for in, want := range cases {
		evs := ParseLine([]byte(in))
		if len(evs) == 0 || evs[0].Kind != want {
			t.Errorf("%s => %+v, want %s", in, evs, want)
		}
	}
	evs := ParseLine([]byte(`{"event":"step_update","step_update":{"step_index":"7","state":"ERROR","step_type":"tool","tool_name":"run_command","error":"boom"}}`))
	if !evs[0].Tool.Failed || evs[0].StepIndex != 7 || evs[0].Tool.Output != "boom" {
		t.Fatalf("failed tool parse: %+v %+v", evs[0], evs[0].Tool)
	}
	if e := ParseLine([]byte(`{"event":"error","error":{"code":429,"message":"RESOURCE_EXHAUSTED"}}`)); !strings.Contains(e[0].ErrorText, "429") {
		t.Fatalf("error text = %q", e[0].ErrorText)
	}
	if ParseLine([]byte("   ")) != nil {
		t.Fatal("blank should yield nothing")
	}
}

func TestBuildArgs(t *testing.T) {
	a := BuildArgs(Options{Prompt: "hi", Model: "m1", Mode: "auto", Conversation: "c1", PrintTimeout: 20 * time.Minute})
	got := strings.Join(a, " ")
	want := "-p hi --output-format stream-json --disable-slash-commands --model m1 --mode auto --conversation c1 --print-timeout 20m"
	if got != want {
		t.Fatalf("args:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(strings.Join(BuildArgs(Options{Prompt: "x"}), " "), "--model") {
		t.Fatal("empty model must not be passed")
	}
}

func TestTruncateMiddle(t *testing.T) {
	s := strings.Repeat("é", 1000) // 2000 bytes
	out := TruncateMiddle(s, 500)
	if len(out) > 500 {
		t.Fatalf("len=%d", len(out))
	}
	if !strings.Contains(out, "truncated") {
		t.Fatal("marker missing")
	}
	if !utf8Valid(out) {
		t.Fatal("invalid utf8")
	}
	if TruncateMiddle("abc", 10) != "abc" {
		t.Fatal("short string altered")
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}

func TestParseModels(t *testing.T) {
	m := ParseModels("Fetching available models...\ngemini-4-neon-high\tGemini 4 Neon (High)\n\nclaude-x\tClaude X\n")
	if len(m) != 2 || m[0][0] != "gemini-4-neon-high" || m[1][1] != "Claude X" {
		t.Fatalf("%v", m)
	}
}

// writeFakeAgy creates a shell script that mimics agy's stream-json output.
func writeFakeAgy(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunFakeAgy(t *testing.T) {
	bin := writeFakeAgy(t, `
echo '{"event":"init","conversation_id":"conv-1","init":{}}'
echo 'warning: --mode auto is not available' >&2
echo '{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"ls"}}}}'
echo '{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"ls"},"output":"a"}}}'
echo '{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hel"}}'
echo '{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"lo"}}'
echo '{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"Hello"}}'
`)
	var kinds []Kind
	res, err := Run(context.Background(), Options{Binary: bin, Prompt: "x", Dir: t.TempDir()}, func(e Event) {
		kinds = append(kinds, e.Kind)
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.ConversationID != "conv-1" || res.Response != "Hello" || !res.OK() {
		t.Fatalf("res = %+v", res)
	}
	if len(res.Stderr) != 1 {
		t.Fatalf("stderr = %v", res.Stderr)
	}
	if len(kinds) < 6 {
		t.Fatalf("kinds = %v", kinds)
	}
}

func TestRunFailureNoResult(t *testing.T) {
	bin := writeFakeAgy(t, `echo 'Error: 429 Too Many Requests: quota exceeded' >&2; exit 3`)
	res, err := Run(context.Background(), Options{Binary: bin, Prompt: "x"}, nil)
	if err == nil || res.ExitCode != 3 || !strings.Contains(res.Diagnostics(), "429") {
		t.Fatalf("err=%v res=%+v", err, res)
	}
}

func TestRunCancelKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	bin := writeFakeAgy(t, `
echo '{"event":"init","conversation_id":"c"}'
sleep 300 &
echo $! > `+pidFile+`
trap '' TERM
wait
`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		_, runErr = Run(ctx, Options{Binary: bin, Prompt: "x", KillGrace: 300 * time.Millisecond}, nil)
		close(done)
	}()
	// wait for child pid
	var pid int
	for i := 0; i < 100; i++ {
		b, err := os.ReadFile(pidFile)
		if err == nil && len(strings.TrimSpace(string(b))) > 0 {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("child never started")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if runErr == nil {
		t.Fatal("expected context error")
	}
	time.Sleep(100 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err == nil {
		// might be a zombie awaiting reaping by init; check /proc state
		if st, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); !strings.Contains(string(st), ") Z") {
			t.Fatalf("grandchild %d still alive", pid)
		}
	}
}

func TestRunHugeNDJSONLineOver1MB(t *testing.T) {
	bigText := strings.Repeat("x", 1500*1024) // >1.4 MiB single NDJSON line
	payload, err := json.Marshal(map[string]any{
		"event": "result",
		"result": map[string]any{
			"conversation_id": "conv-big",
			"status":          "SUCCESS",
			"response":        bigText,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	jsonFile := filepath.Join(t.TempDir(), "big.ndjson")
	if err := os.WriteFile(jsonFile, append(payload, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := writeFakeAgy(t, "cat "+strconv.Quote(jsonFile)+"\n")
	res, err := Run(t.Context(), Options{Binary: bin, Prompt: "big", Dir: t.TempDir()}, nil)
	if err != nil {
		t.Fatalf("expected Run to handle >1MB NDJSON line cleanly, got: %v", err)
	}
	if len(res.Response) != len(bigText) || res.ConversationID != "conv-big" {
		t.Fatalf("unexpected response len=%d conv=%q", len(res.Response), res.ConversationID)
	}
}

func TestBuildArgsEffortAndParseMCPList(t *testing.T) {
	args := BuildArgs(Options{Prompt: "hi", Model: "m1", Effort: "high"})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--effort high") {
		t.Fatalf("expected --effort high in args: %v", args)
	}

	if got := ParseMCPList("No MCP servers configured.\n"); len(got) != 0 {
		t.Fatalf("expected empty list, got %+v", got)
	}
	sample := "fs: npx -y @modelcontextprotocol/server-filesystem /work (enabled)\n" +
		"docs: https://example.com/mcp [disabled]\n"
	servers := ParseMCPList(sample)
	if len(servers) != 2 {
		t.Fatalf("expected 2 MCP servers, got %+v", servers)
	}
	if servers[0].Name != "fs" || !servers[0].Enabled || servers[0].Transport != "stdio" {
		t.Fatalf("unexpected first server: %+v", servers[0])
	}
	if servers[1].Name != "docs" || servers[1].Enabled || servers[1].Transport != "http" {
		t.Fatalf("unexpected second server: %+v", servers[1])
	}

	tc := &ToolCall{
		Name: "invoke_subagent",
		Params: map[string]any{
			"Role":   "Security Auditor",
			"Model":  "inherit",
			"Prompt": "Check auth package",
		},
	}
	sc, ok := tc.AsSubagent("gemini-4-neon-high")
	if !ok || sc.Role != "Security Auditor" || sc.Model != "gemini-4-neon-high" || sc.Task != "Check auth package" {
		t.Fatalf("unexpected subagent extraction: ok=%v sc=%+v", ok, sc)
	}
	if _, ok := (&ToolCall{Name: "read_file"}).AsSubagent("m"); ok {
		t.Fatal("read_file must not be classified as subagent")
	}
}

func TestParseLineEdgeCases(t *testing.T) {
	// Flat step payload without nested step_update/step object.
	flatStep := ParseLine([]byte(`{"event":"step","step_index":"3","state":"ACTIVE","step_type":"agent_response","text_delta":"hi"}`))
	if len(flatStep) != 1 || flatStep[0].Kind != KindText || flatStep[0].StepIndex != 3 || flatStep[0].Text != "hi" {
		t.Fatalf("flat step = %+v", flatStep)
	}

	// Flat final result with numeric conversation_id and string duration_seconds.
	flatRes := ParseLine([]byte(`{"event":"final","conversation_id":123,"status":"OK","response":"done","duration_seconds":"1.5"}`))
	if len(flatRes) != 1 || flatRes[0].Kind != KindResult || flatRes[0].ConversationID != "123" || flatRes[0].Duration != 1.5 {
		t.Fatalf("flat result = %+v", flatRes)
	}

	// Tool info with object output and bool error.
	toolDrift := ParseLine([]byte(`{"type":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"check","tool_info":{"output":{"ok":true},"error":true}}}`))
	if len(toolDrift) != 1 || toolDrift[0].Kind != KindToolEnd || !toolDrift[0].Tool.Failed || toolDrift[0].Tool.Output != `{"ok":true}` {
		t.Fatalf("tool drift = %+v", toolDrift)
	}

	// Non-object type-drift on nested fields must never regress to KindNonJSON.
	driftCases := []struct {
		name  string
		input string
		check func(t *testing.T, evs []Event)
	}{
		{
			name:  "non-object usage in result",
			input: `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"ok","usage":"n/a"}}`,
			check: func(t *testing.T, evs []Event) {
				if len(evs) != 1 || evs[0].Kind != KindResult || evs[0].Response != "ok" || evs[0].Usage != nil {
					t.Fatalf("got %+v", evs)
				}
			},
		},
		{
			name:  "non-object result falls back to flat root",
			input: `{"event":"result","result":"ok","conversation_id":"c2","status":"SUCCESS","response":"flat"}`,
			check: func(t *testing.T, evs []Event) {
				if len(evs) != 1 || evs[0].Kind != KindResult || evs[0].ConversationID != "c2" || evs[0].Response != "flat" {
					t.Fatalf("got %+v", evs)
				}
			},
		},
		{
			name:  "non-object parameters in tool_info",
			input: `{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":"ls"}}}`,
			check: func(t *testing.T, evs []Event) {
				if len(evs) != 1 || evs[0].Kind != KindToolStart || evs[0].Tool == nil || evs[0].Tool.Name != "run_command" || evs[0].Tool.Params != nil {
					t.Fatalf("got %+v", evs)
				}
			},
		},
		{
			name:  "non-object tool_info and usage in step",
			input: `{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":"bad","usage":42}}`,
			check: func(t *testing.T, evs []Event) {
				if len(evs) != 1 || evs[0].Kind != KindToolEnd || evs[0].Tool == nil || evs[0].Tool.Name != "read_file" || evs[0].Usage != nil {
					t.Fatalf("got %+v", evs)
				}
			},
		},
		{
			name:  "non-object init",
			input: `{"event":"init","conversation_id":"c3","init":123}`,
			check: func(t *testing.T, evs []Event) {
				if len(evs) != 1 || evs[0].Kind != KindInit || evs[0].ConversationID != "c3" {
					t.Fatalf("got %+v", evs)
				}
			},
		},
		{
			name:  "non-object step_update falls back to flat root",
			input: `{"event":"step_update","step_update":["bad"],"step_type":"agent_response","state":"ACTIVE","text_delta":"hey"}`,
			check: func(t *testing.T, evs []Event) {
				if len(evs) != 1 || evs[0].Kind != KindText || evs[0].Text != "hey" {
					t.Fatalf("got %+v", evs)
				}
			},
		},
	}
	for _, tc := range driftCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, ParseLine([]byte(tc.input)))
		})
	}
}

func TestReadLinesLargeAndStderrCap(t *testing.T) {
	// >256 KiB single line without trailing newline.
	big := strings.Repeat("a", 300*1024)
	var got []string
	readLines(strings.NewReader(big+"\nshort"), func(b []byte) {
		got = append(got, string(b))
	})
	if len(got) != 2 || strings.TrimSuffix(got[0], "\n") != big || got[1] != "short" {
		t.Fatalf("readLines got %d lines (first len=%d)", len(got), len(got[0]))
	}

	acc := &runAccumulator{onEvent: func(Event) {}}
	for i := range 310 {
		acc.emit(Event{Kind: KindStderr, Text: "line-" + strconv.Itoa(i)})
	}
	res := acc.finish("m", time.Now(), false, nil)
	if len(res.Stderr) != 200 {
		t.Fatalf("stderr len = %d, want 200", len(res.Stderr))
	}
	if res.Stderr[0] != "line-110" || res.Stderr[199] != "line-309" {
		t.Fatalf("stderr tail = %q .. %q", res.Stderr[0], res.Stderr[199])
	}
}

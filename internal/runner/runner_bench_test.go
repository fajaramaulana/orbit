package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	benchTextDeltaLine = []byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hello world, streaming token delta from agy."}}`)
	benchToolLine      = []byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."},"output":"ok  github.com/fajaramaulana/orbit/internal/runner 0.12s"},"duration_seconds":0.15,"usage":{"input_tokens":1200,"output_tokens":45,"total_tokens":1245}}}`)
	benchResultLine    = []byte(`{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"Done implementing changes.","duration_seconds":2.5,"num_turns":3,"usage":{"input_tokens":5000,"output_tokens":300,"thinking_tokens":100,"cache_read_tokens":2000,"total_tokens":7400}}}`)
)

func BenchmarkParseLineTextDelta(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		evs := ParseLine(benchTextDeltaLine)
		if len(evs) == 0 {
			b.Fatal("expected events")
		}
	}
}

func BenchmarkParseLineTool(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		evs := ParseLine(benchToolLine)
		if len(evs) == 0 {
			b.Fatal("expected events")
		}
	}
}

func BenchmarkParseLineResult(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		evs := ParseLine(benchResultLine)
		if len(evs) == 0 {
			b.Fatal("expected events")
		}
	}
}

func BenchmarkParseToolsNDJSON(b *testing.B) {
	raw, err := os.ReadFile(filepath.Join("testdata", "tools.ndjson"))
	if err != nil {
		b.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, ln := range lines {
			_ = ParseLine(ln)
		}
	}
}

func BenchmarkReadLines(b *testing.B) {
	payload := bytes.Repeat(append(append([]byte{}, benchTextDeltaLine...), '\n'), 200)
	var r bytes.Reader
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r.Reset(payload)
		readLines(&r, func(line []byte) {
			if len(line) == 0 {
				b.Fatal("empty line")
			}
		})
	}
}

func BenchmarkRunAccumulatorEmit(b *testing.B) {
	evText := Event{Kind: KindText, ConversationID: "conv-1", Text: "delta "}
	evStderr := Event{Kind: KindStderr, Text: strings.Repeat("warn ", 10)}
	b.ReportAllocs()
	for b.Loop() {
		acc := &runAccumulator{onEvent: func(Event) {}}
		for i := range 250 {
			if i%5 == 0 {
				acc.emit(evText)
			}
			acc.emit(evStderr)
		}
	}
}

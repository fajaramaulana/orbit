package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fajaramaulana/orbit/internal/runner"
)

func TestMemoryConfigDefaultsAndToggle(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_MEMORY", "")

	def := DefaultConfig()
	if def.Memory.Backend != MemoryBackendOff {
		t.Fatalf("expected default memory backend %q, got %q", MemoryBackendOff, def.Memory.Backend)
	}
	if def.Memory.MaxBytes != DefaultMemoryMaxBytes {
		t.Fatalf("expected default max_bytes %d, got %d", DefaultMemoryMaxBytes, def.Memory.MaxBytes)
	}
	if def.Memory.IsLocal() {
		t.Fatal("default MemoryConfig.IsLocal() should be false")
	}

	t.Setenv("ORBIT_MEMORY", "local")
	loaded := LoadConfig()
	if !loaded.Memory.IsLocal() || loaded.Memory.Backend != MemoryBackendLocal {
		t.Fatalf("expected ORBIT_MEMORY=local to enable local backend, got %+v", loaded.Memory)
	}

	e := New(t.TempDir(), DefaultConfig())
	t.Cleanup(e.Shutdown)
	if _, err := e.SetMemoryBackend("invalid"); err == nil {
		t.Fatal("expected error for invalid memory backend")
	}
	b, err := e.SetMemoryBackend("local")
	if err != nil || b != MemoryBackendLocal {
		t.Fatalf("SetMemoryBackend(local) = (%q, %v)", b, err)
	}
	if snap := e.Snapshot(); snap.MemoryBackend != MemoryBackendLocal {
		t.Fatalf("Snapshot.MemoryBackend = %q, want local", snap.MemoryBackend)
	}
	if _, err := e.SetMemoryMaxBytes(100); err == nil {
		t.Fatal("expected error when max_bytes < MinMemoryMaxBytes")
	}
	n, err := e.SetMemoryMaxBytes(1024)
	if err != nil || n != 1024 {
		t.Fatalf("SetMemoryMaxBytes(1024) = (%d, %v)", n, err)
	}
}

func TestMemoryOffVsLocalWriteReadAndZeroRepoClutter(t *testing.T) {
	runLoopWithMemory := func(t *testing.T, backend string) ([]string, string, string) {
		t.Helper()
		h := newHarness(t)
		if backend == MemoryBackendLocal {
			if _, err := h.e.SetMemoryBackend(MemoryBackendLocal); err != nil {
				t.Fatalf("SetMemoryBackend: %v", err)
			}
			// Pre-seed memory_summary.md to verify recall on session start.
			if _, err := WriteRepoMemory(h.e.Repo(), "## Architecture\n- Pre-seeded repo fact", DefaultMemoryMaxBytes); err != nil {
				t.Fatalf("WriteRepoMemory: %v", err)
			}
		}

		var mu sync.Mutex
		var promptsSeen []string
		var summaryPromptSeen bool

		h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			mu.Lock()
			promptsSeen = append(promptsSeen, opts.Prompt)
			mu.Unlock()

			switch {
			case strings.Contains(opts.Prompt, "LOCAL SESSION MEMORY CONSOLIDATION"):
				mu.Lock()
				summaryPromptSeen = true
				mu.Unlock()
				return runner.Result{
					GotResult: true,
					Status:    "SUCCESS",
					Response:  "# Repo Memory\n- Consolidated fact from session\n- Build: make test",
				}, nil
			case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "conv-int", Response: "STATUS: READY\n# SPEC\nok"}, nil
			case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "conv-plan", Response: "# PLAN\n1. Do work"}, nil
			case strings.Contains(opts.Prompt, "ROLE: CODER"):
				_ = os.WriteFile(filepath.Join(h.repo, "ok.flag"), []byte("ok\n"), 0o644)
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "conv-code", Response: "implemented"}, nil
			case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
				return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "conv-rev", Response: "VERDICT: APPROVE\nlooks good"}, nil
			default:
				return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
			}
		}

		if err := h.e.StartTask("add feature"); err != nil {
			t.Fatal(err)
		}
		h.waitAwait(AwaitDiscovery)
		if err := h.e.FinishDiscovery(); err != nil {
			t.Fatal(err)
		}
		h.waitAwait(AwaitApproval)
		if err := h.e.Approve(); err != nil {
			t.Fatal(err)
		}
		h.waitAwait(AwaitIdle)

		if backend == MemoryBackendLocal && !summaryPromptSeen {
			t.Fatal("expected memory consolidation turn when backend=local")
		}
		if backend == MemoryBackendOff && summaryPromptSeen {
			t.Fatal("did not expect memory consolidation turn when backend=off")
		}
		entries, err := os.ReadDir(h.repo)
		if err != nil {
			t.Fatalf("ReadDir(repo): %v", err)
		}
		for _, ent := range entries {
			if ent.Name() != "ok.flag" {
				t.Fatalf("unexpected file written inside target repo: %s", ent.Name())
			}
		}
		return promptsSeen, MemorySummaryPath(h.e.Repo()), h.e.session().ID
	}

	offPrompts, offSummaryPath, _ := runLoopWithMemory(t, MemoryBackendOff)
	for _, p := range offPrompts {
		if strings.Contains(p, "REPO MEMORY (local memory_summary.md)") {
			t.Fatal("memory should not be injected when backend=off")
		}
	}
	if _, err := os.Stat(offSummaryPath); !os.IsNotExist(err) {
		t.Fatalf("memory_summary.md should not exist when backend=off (err=%v)", err)
	}

	localPrompts, localSummaryPath, sessID := runLoopWithMemory(t, MemoryBackendLocal)
	injected := false
	for _, p := range localPrompts {
		if strings.Contains(p, "Pre-seeded repo fact") {
			injected = true
			break
		}
	}
	if !injected {
		t.Fatal("expected pre-seeded memory_summary.md to be injected into session prompts when backend=local")
	}
	got, err := os.ReadFile(localSummaryPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", localSummaryPath, err)
	}
	if !strings.Contains(string(got), "Consolidated fact from session") {
		t.Fatalf("unexpected saved memory_summary.md:\n%s", string(got))
	}
	rolloutPath := filepath.Join(filepath.Dir(localSummaryPath), MemoryRolloutDirname, sessID+".md")
	if _, err := os.Stat(rolloutPath); err != nil {
		t.Fatalf("expected rollout file at %s: %v", rolloutPath, err)
	}
}

func TestMemoryPromptInjectionSizeCap(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	repo := DetectRepo(t.TempDir())

	huge := strings.Repeat("line-of-durable-repo-knowledge-0123456789\n", 300) // > 10 KiB
	p, err := WriteRepoMemory(repo, huge, 512)
	if err != nil {
		t.Fatalf("WriteRepoMemory: %v", err)
	}
	onDisk, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(onDisk) > 512 {
		t.Fatalf("saved memory_summary.md exceeded 512 bytes: got %d", len(onDisk))
	}
	if !utf8.Valid(onDisk) {
		t.Fatal("saved memory_summary.md is not valid UTF-8")
	}

	// Write a raw 10 KiB file directly to disk to test read/injection cap too.
	if err := os.WriteFile(p, []byte(huge), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sec, err := LoadRepoMemorySection(repo, 512)
	if err != nil {
		t.Fatalf("LoadRepoMemorySection: %v", err)
	}
	if len(sec) > 512 {
		t.Fatalf("injected memory section exceeded 512 bytes: got %d", len(sec))
	}
	if !utf8.ValidString(sec) {
		t.Fatal("injected memory section is not valid UTF-8")
	}
	if !strings.Contains(sec, "truncated") {
		t.Fatalf("expected truncation marker in capped section:\n%s", sec)
	}
}

func TestMemoryFailOpenMissingAndCorruptSummary(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, p string)
	}{
		{
			name:  "missing",
			setup: func(t *testing.T, p string) {},
		},
		{
			name: "nul_and_invalid_utf8",
			setup: func(t *testing.T, p string) {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte{0xff, 0xfe, 0x00, 'a'}, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "empty",
			setup: func(t *testing.T, p string) {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("   \n\t "), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "directory_at_summary_path",
			setup: func(t *testing.T, p string) {
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if _, err := h.e.SetMemoryBackend(MemoryBackendLocal); err != nil {
				t.Fatalf("SetMemoryBackend: %v", err)
			}
			tc.setup(t, MemorySummaryPath(h.e.Repo()))

			h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
				switch {
				case strings.Contains(opts.Prompt, "LOCAL SESSION MEMORY CONSOLIDATION"):
					return runner.Result{GotResult: true, Status: "SUCCESS", Response: "# Summary\n- ok"}, nil
				case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c1", Response: "STATUS: READY\n# SPEC\nok"}, nil
				case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c2", Response: "# PLAN\n1. step"}, nil
				case strings.Contains(opts.Prompt, "ROLE: CODER"):
					_ = os.WriteFile(filepath.Join(h.repo, "ok.flag"), []byte("ok\n"), 0o644)
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c3", Response: "done"}, nil
				case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c4", Response: "VERDICT: APPROVE\nok"}, nil
				default:
					return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
				}
			}

			if err := h.e.StartTask("run with bad memory"); err != nil {
				t.Fatal(err)
			}
			msgs0 := h.waitAwait(AwaitDiscovery)
			if err := h.e.FinishDiscovery(); err != nil {
				t.Fatal(err)
			}
			msgs1 := h.waitAwait(AwaitApproval)
			if err := h.e.Approve(); err != nil {
				t.Fatal(err)
			}
			msgs2 := h.waitAwait(AwaitIdle)

			allMsgs := append(append(msgs0, msgs1...), msgs2...)
			sawWarn := false
			for _, m := range allMsgs {
				if im, ok := m.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, "Local memory") {
					sawWarn = true
					break
				}
			}
			if !sawWarn {
				t.Fatal("expected LWarn for missing/corrupt local memory")
			}
			snap := h.e.Snapshot()
			if snap.Status != StatusSuccess || snap.Verdict != VerdictApprove {
				t.Fatalf("expected StatusSuccess + APPROVE, got status=%q verdict=%q", snap.Status, snap.Verdict)
			}
		})
	}
}

func TestMemoryFailOpenSummarizationErrorAndTimeout(t *testing.T) {
	cases := []struct {
		name      string
		blockTime time.Duration
		retErr    error
	}{
		{name: "error", retErr: errors.New("agy boom")},
		{name: "timeout", blockTime: 250 * time.Millisecond},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if _, err := h.e.SetMemoryBackend(MemoryBackendLocal); err != nil {
				t.Fatalf("SetMemoryBackend: %v", err)
			}
			h.e.mu.Lock()
			h.e.memoryTimeout = 40 * time.Millisecond
			h.e.mu.Unlock()

			const original = "# Existing\n- Keep me intact"
			p, err := WriteRepoMemory(h.e.Repo(), original, DefaultMemoryMaxBytes)
			if err != nil {
				t.Fatalf("WriteRepoMemory: %v", err)
			}

			h.e.runFunc = func(ctx context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
				switch {
				case strings.Contains(opts.Prompt, "LOCAL SESSION MEMORY CONSOLIDATION"):
					if tc.blockTime > 0 {
						select {
						case <-time.After(tc.blockTime):
							return runner.Result{GotResult: true, Status: "SUCCESS", Response: "should not overwrite"}, nil
						case <-ctx.Done():
							return runner.Result{Canceled: true}, ctx.Err()
						}
					}
					return runner.Result{}, tc.retErr
				case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c1", Response: "STATUS: READY\n# SPEC\nok"}, nil
				case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c2", Response: "# PLAN\n1. step"}, nil
				case strings.Contains(opts.Prompt, "ROLE: CODER"):
					_ = os.WriteFile(filepath.Join(h.repo, "ok.flag"), []byte("ok\n"), 0o644)
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c3", Response: "done"}, nil
				case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
					return runner.Result{GotResult: true, Status: "SUCCESS", ConversationID: "c4", Response: "VERDICT: APPROVE\nok"}, nil
				default:
					return runner.Result{GotResult: true, Status: "SUCCESS", Response: "ok"}, nil
				}
			}

			if err := h.e.StartTask("finish even if memory fails"); err != nil {
				t.Fatal(err)
			}
			h.waitAwait(AwaitDiscovery)
			if err := h.e.FinishDiscovery(); err != nil {
				t.Fatal(err)
			}
			h.waitAwait(AwaitApproval)
			if err := h.e.Approve(); err != nil {
				t.Fatal(err)
			}
			msgs := h.waitAwait(AwaitIdle)

			sawWarn := false
			for _, m := range msgs {
				if im, ok := m.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, "Local memory") {
					sawWarn = true
					break
				}
			}
			if !sawWarn {
				t.Fatal("expected LWarn on memory summarization failure/timeout")
			}

			got, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if strings.TrimSpace(string(got)) != original {
				t.Fatalf("existing memory_summary.md was modified: got %q, want %q", string(got), original)
			}
			snap := h.e.Snapshot()
			if snap.Status != StatusSuccess || snap.Verdict != VerdictApprove {
				t.Fatalf("expected StatusSuccess + APPROVE, got status=%q verdict=%q", snap.Status, snap.Verdict)
			}
		})
	}
}

func TestMemorySummarizeEffortSuffixAndWarnReset(t *testing.T) {
	cases := []struct {
		name       string
		fastModel  string
		wantEffort string
	}{
		{name: "default_effort_suffixed_fast_model", fastModel: "gemini-3.8-flash-medium", wantEffort: ""},
		{name: "unsuffixed_fast_model", fastModel: "fast-m", wantEffort: "low"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.e.mu.Lock()
			h.e.cfg.FastModel = tc.fastModel
			h.e.cfg.FastChain = []string{tc.fastModel}
			h.e.mu.Unlock()
			if _, err := h.e.SetMemoryBackend(MemoryBackendLocal); err != nil {
				t.Fatalf("SetMemoryBackend: %v", err)
			}

			// First read while missing triggers memory_read warnOnce.
			if sec := h.e.memorySection(); sec != "" {
				t.Fatalf("expected empty section when missing, got %q", sec)
			}
			h.e.mu.Lock()
			warnedBefore := h.e.warned["memory_read"]
			h.e.mu.Unlock()
			if !warnedBefore {
				t.Fatal("expected memory_read warning recorded on missing file")
			}

			var gotOpts runner.Options
			h.e.mu.Lock()
			h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
				gotOpts = opts
				return runner.Result{GotResult: true, Status: "SUCCESS", Response: "# Memory\n- saved fact"}, nil
			}
			h.e.mu.Unlock()

			s, err := NewSession(h.e.Repo(), "check effort suffix", 3)
			if err != nil {
				t.Fatalf("NewSession: %v", err)
			}
			s.Status = StatusSuccess
			s.Verdict = VerdictApprove
			h.e.updateSessionMemory(context.Background(), s)

			if gotOpts.Model != tc.fastModel {
				t.Fatalf("summarize model = %q, want %q", gotOpts.Model, tc.fastModel)
			}
			if gotOpts.Effort != tc.wantEffort {
				t.Fatalf("summarize effort for %q = %q, want %q", tc.fastModel, gotOpts.Effort, tc.wantEffort)
			}

			// Successful write must clear memory_read warned flag so later corruption warns again.
			h.e.mu.Lock()
			warnedAfter := h.e.warned["memory_read"]
			h.e.mu.Unlock()
			if warnedAfter {
				t.Fatal("expected memory_read warned flag to be cleared after successful WriteRepoMemory")
			}
		})
	}
}

package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

func TestEvaluateTokenEfficiency(t *testing.T) {
	t.Run("zero tokens safe guard", func(t *testing.T) {
		rep := EvaluateTokenEfficiency(SessionTelemetry{RTKSavedTokens: 120, CavemanEstSaved: 30}, GlobalStats{}, EfficiencyOptions{Mode: ModeLoop})
		if rep.Verdict != EfficiencyIrit || rep.Score != 100 || rep.SavedTokens != 150 {
			t.Fatalf("unexpected zero-token report: %+v", rep)
		}
		if len(rep.Reasons) != 0 || len(rep.Suggestions) != 0 {
			t.Fatalf("expected no reasons/suggestions on 0 tokens, got %+v", rep)
		}
	})

	t.Run("irit low-token session", func(t *testing.T) {
		var st SessionTelemetry
		st.RecordCall("coder", "fast-m", &runner.Usage{
			InputTokens:     8_000,
			OutputTokens:    2_000,
			ThinkingTokens:  1_000,
			CacheReadTokens: 4_000,
			TotalTokens:     11_000,
		}, time.Second, CavemanFull)
		rep := EvaluateTokenEfficiency(st, GlobalStats{}, EfficiencyOptions{
			Mode:          ModeLoop,
			Iterations:    1,
			Caveman:       CavemanFull,
			TokenCompress: true,
			HeavyModel:    "heavy-m",
			FastModel:     "fast-m",
		})
		if rep.Verdict != EfficiencyIrit || rep.Score < 75 {
			t.Fatalf("expected IRIT (>=75), got %+v", rep)
		}
		if rep.TopRole != "coder" || rep.TopModel != "fast-m" {
			t.Fatalf("unexpected top buckets: role=%q model=%q", rep.TopRole, rep.TopModel)
		}
	})

	t.Run("normal moderate session without baseline when sessions < 3", func(t *testing.T) {
		var st SessionTelemetry
		st.RecordCall("coder", "heavy-m", &runner.Usage{
			InputTokens:    45_000,
			OutputTokens:   8_000,
			ThinkingTokens: 12_000,
			TotalTokens:    65_000,
		}, time.Second, CavemanFull)
		// Only 2 sessions in global -> baseline must be ignored.
		g := GlobalStats{
			Total:        UsageStats{TotalTokens: 20_000},
			SessionsSeen: map[string]bool{"s1": true, "s2": true},
		}
		rep := EvaluateTokenEfficiency(st, g, EfficiencyOptions{
			Mode:             ModeLoop,
			Iterations:       1,
			FailedIterations: 1,
			Caveman:          CavemanFull,
			TokenCompress:    true,
			HeavyModel:       "heavy-m",
		})
		if rep.BaselineAvgTokens != 0 {
			t.Fatalf("expected no baseline when SessionsCount < 3, got %d", rep.BaselineAvgTokens)
		}
		// Score: 100 - 15 (>50k) = 85 -> IRIT; bump thinking to push into NORMAL.
		st.RecordCall("reviewer", "heavy-m", &runner.Usage{
			InputTokens:    5_000,
			OutputTokens:   1_000,
			ThinkingTokens: 60_000,
			TotalTokens:    66_000,
		}, time.Second, CavemanFull)
		rep2 := EvaluateTokenEfficiency(st, g, EfficiencyOptions{
			Mode:          ModeLoop,
			Iterations:    1,
			Caveman:       CavemanFull,
			TokenCompress: true,
			HeavyModel:    "heavy-m",
		})
		if rep2.Verdict != EfficiencyNormal || rep2.Score < 45 || rep2.Score >= 75 {
			t.Fatalf("expected NORMAL (45..74), got verdict=%s score=%d reasons=%v", rep2.Verdict, rep2.Score, rep2.Reasons)
		}
	})

	t.Run("boros with thinking, bloat, retries, cache low, heavy dominance, and baseline >= 3", func(t *testing.T) {
		var st SessionTelemetry
		for range 3 {
			st.RecordCall("coder", "heavy-m", &runner.Usage{
				InputTokens:     40_000,
				OutputTokens:    500,
				ThinkingTokens:  50_000,
				CacheReadTokens: 1_000,
				TotalTokens:     90_500,
			}, time.Second, CavemanOff)
		}
		g := GlobalStats{
			Total:        UsageStats{TotalTokens: 150_000},
			SessionsSeen: map[string]bool{"s1": true, "s2": true, "s3": true},
		}
		rep := EvaluateTokenEfficiency(st, g, EfficiencyOptions{
			Mode:             ModeLoop,
			Iterations:       3,
			FailedIterations: 2,
			Caveman:          CavemanOff,
			Effort:           "",
			TokenCompress:    false,
			EconomyMode:      false,
			PinnedCount:      2,
			HeavyModel:       "heavy-m",
			FastModel:        "fast-m",
		})
		if rep.Verdict != EfficiencyBoros || rep.Score >= 45 {
			t.Fatalf("expected BOROS (<45), got verdict=%s score=%d", rep.Verdict, rep.Score)
		}
		if rep.BaselineAvgTokens != 50_000 || rep.DeltaVsBaselinePct <= 35 {
			t.Fatalf("expected historical baseline 50000 and positive delta >35%%, got avg=%d delta=%.1f", rep.BaselineAvgTokens, rep.DeltaVsBaselinePct)
		}
		if len(rep.Reasons) < 5 {
			t.Fatalf("expected multiple waste reasons, got %v", rep.Reasons)
		}
		if len(rep.Suggestions) == 0 || len(rep.Suggestions) > 3 {
			t.Fatalf("expected 1..3 deduplicated suggestions, got %v", rep.Suggestions)
		}
		md := FormatEfficiencyMarkdown(rep, st)
		for _, want := range []string{"Token Efficiency Summary", "BOROS", "Diagnosis", "Actionable Suggestions", "By Role", "By Model"} {
			if !strings.Contains(md, want) {
				t.Errorf("FormatEfficiencyMarkdown missing %q:\n%s", want, md)
			}
		}
		line := FormatTurnEfficiencyLine(rep, "heavy-m", "high")
		if !strings.Contains(line, "BOROS") || !strings.Contains(line, "Tip:") {
			t.Errorf("expected BOROS turn line with Tip, got %q", line)
		}
	})
}

func TestCompressDiffLockfilesCollapsedAndSourcePreserved(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))

	var lockLines strings.Builder
	for i := range 30 {
		lockLines.WriteString("+github.com/example/pkg v1.0.")
		lockLines.WriteString(strings.Repeat("a", i+5))
		lockLines.WriteString(" h1:deadbeef\n")
	}

	raw := strings.Join([]string{
		"diff --git a/go.sum b/go.sum",
		"index 111..222 100644",
		"--- a/go.sum",
		"+++ b/go.sum",
		"@@ -1,2 +1,32 @@",
		strings.TrimRight(lockLines.String(), "\n"),
		"diff --git a/package-lock.json b/package-lock.json",
		"--- a/package-lock.json",
		"+++ b/package-lock.json",
		"@@ -1,3 +1,5 @@",
		"+  \"version\": \"1.2.3\",",
		"-  \"version\": \"1.2.2\",",
		"diff --git a/web/foo.min.js b/web/foo.min.js",
		"--- a/web/foo.min.js",
		"+++ b/web/foo.min.js",
		"@@ -1 +1 @@",
		"+" + strings.Repeat("var a=1;", 40),
		"diff --git a/internal/app.go b/internal/app.go",
		"index aaa..bbb 100644",
		"--- a/internal/app.go",
		"+++ b/internal/app.go",
		"@@ -10,3 +10,4 @@ func run() error {",
		" \tif err != nil {",
		"+\t\treturn fmt.Errorf(\"important source error: %w\", err)",
		" \t}",
	}, "\n")

	compressed, saved := CompressDiff(raw)
	if saved <= 0 {
		t.Fatalf("expected positive savedBytes, got %d", saved)
	}
	for _, wantStub := range []string{
		"[diff-compressed: go.sum (+30/-0 lines, lockfile/generated omitted)]",
		"[diff-compressed: package-lock.json (+1/-1 lines, lockfile/generated omitted)]",
		"[diff-compressed: web/foo.min.js (+1/-0 lines, lockfile/generated omitted)]",
	} {
		if !strings.Contains(compressed, wantStub) {
			t.Errorf("expected stub %q in compressed diff:\n%s", wantStub, compressed)
		}
	}
	if strings.Contains(compressed, "h1:deadbeef") {
		t.Errorf("lockfile body should be omitted:\n%s", compressed)
	}
	if !strings.Contains(compressed, `return fmt.Errorf("important source error: %w", err)`) {
		t.Errorf("source hunk must be 100%% preserved:\n%s", compressed)
	}

	// Verify compressDiffIfEnabled records RTK telemetry.
	cfg := DefaultConfig()
	cfg.TokenCompress = true
	e := New(t.TempDir(), cfg)
	t.Cleanup(e.Shutdown)
	got := e.compressDiffIfEnabled(raw)
	if got != compressed {
		t.Fatalf("compressDiffIfEnabled output mismatch")
	}
	snapTele := e.SessionTelemetrySnapshot()
	if snapTele.RTKSavedBytes != saved || snapTele.RTKSavedTokens != saved/4 {
		t.Fatalf("expected RTK telemetry savedBytes=%d savedTokens=%d, got bytes=%d tokens=%d",
			saved, saved/4, snapTele.RTKSavedBytes, snapTele.RTKSavedTokens)
	}
}

func TestEffectiveEffortAutoAndUserOverride(t *testing.T) {
	autoStd := DefaultConfig()
	autoStd.Effort = ""
	autoStd.EconomyMode = false

	autoEco := DefaultConfig()
	autoEco.Effort = ""
	autoEco.EconomyMode = true

	override := DefaultConfig()
	override.Effort = "xhigh"
	override.EconomyMode = true

	cases := []struct {
		name        string
		cfg         Config
		role        prompts.Role
		isFast      bool
		fastFails   int
		isEscalated bool
		want        string
	}{
		{"interviewer std", autoStd, prompts.Interviewer, false, 0, false, "medium"},
		{"goal interviewer std", autoStd, prompts.GoalInterviewer, false, 0, false, "medium"},
		{"spec std", autoStd, prompts.SpecRequest, false, 0, false, "medium"},
		{"interviewer eco", autoEco, prompts.Interviewer, true, 0, false, "low"},
		{"spec eco", autoEco, prompts.SpecRequest, true, 0, false, "low"},
		{"planner std", autoStd, prompts.Planner, false, 0, false, "high"},
		{"planner eco stays high", autoEco, prompts.Planner, false, 0, false, "high"},
		{"reviewer std", autoStd, prompts.Reviewer, false, 0, false, "high"},
		{"reviewer eco stays high", autoEco, prompts.Reviewer, false, 0, false, "high"},
		{"coder heavy", autoStd, prompts.Coder, false, 0, false, "high"},
		{"coder fast first fail=0", autoStd, prompts.Coder, true, 0, false, "low"},
		{"coder fast fail=1 bumps medium", autoStd, prompts.Coder, true, 1, false, "medium"},
		{"coder escalated high", autoStd, prompts.Coder, true, 1, true, "high"},
		{"quick std", autoStd, prompts.Quick, false, 0, false, "medium"},
		{"quick eco", autoEco, prompts.Quick, true, 0, false, "low"},
		{"explicit override wins coder", override, prompts.Coder, true, 0, false, "xhigh"},
		{"explicit override wins planner", override, prompts.Planner, false, 0, false, "xhigh"},
		{"explicit override wins quick", override, prompts.Quick, true, 0, false, "xhigh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EffectiveEffort(tc.cfg, tc.role, tc.isFast, tc.fastFails, tc.isEscalated)
			if got != tc.want {
				t.Fatalf("EffectiveEffort = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEconomyModeRoutingAndEscalation(t *testing.T) {
	t.Run("PickModelForConfig routes iter-1 to fast in economy and escalates on failure", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.HeavyModel = "heavy-m"
		cfg.FastModel = "fast-m"
		cfg.EconomyMode = true

		s := &Session{CompletedIter: 0}
		m, _, isFast := PickModelForConfig(s, cfg)
		if m != "fast-m" || !isFast {
			t.Fatalf("iter-1 economy expected fast-m, got %q isFast=%v", m, isFast)
		}
		// 1st verify fail -> still fast
		s.CompletedIter = 1
		s.LastFailure = "verify"
		s.FastFails = 1
		m, _, isFast = PickModelForConfig(s, cfg)
		if m != "fast-m" || !isFast {
			t.Fatalf("1st verify fail expected fast-m, got %q isFast=%v", m, isFast)
		}
		// 2nd verify fail -> escalate to heavy
		s.FastFails = 2
		m, _, isFast = PickModelForConfig(s, cfg)
		if m != "heavy-m" || isFast {
			t.Fatalf("2nd verify fail expected heavy-m escalation, got %q isFast=%v", m, isFast)
		}
		// Review rejection -> heavy
		s.LastFailure = "review"
		s.FastFails = 0
		m, _, isFast = PickModelForConfig(s, cfg)
		if m != "heavy-m" || isFast {
			t.Fatalf("review rejection expected heavy-m, got %q isFast=%v", m, isFast)
		}
	})

	t.Run("end-to-end economy routing across interview, spec, plan, code, review, ask", func(t *testing.T) {
		h := newHarness(t)
		h.e.mu.Lock()
		h.e.cfg.EconomyMode = true
		h.e.mu.Unlock()

		type callRec struct {
			role   string
			model  string
			effort string
		}
		var mu sync.Mutex
		var calls []callRec
		coderRuns := 0

		h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			role := "quick"
			var resp string
			switch {
			case strings.Contains(opts.Prompt, "WRITE THE FINAL SPEC"):
				role = "spec"
				resp = "# SPEC\n## Goal\nCreate ok.flag"
			case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
				role = "interviewer"
				resp = "All clear.\nSTATUS: READY"
			case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
				role = "planner"
				resp = "# PLAN\n1. Create ok.flag"
			case strings.Contains(opts.Prompt, "ROLE: CODER") || opts.Conversation == "conv-coder":
				role = "coder"
				mu.Lock()
				coderRuns++
				c := coderRuns
				mu.Unlock()
				if c >= 2 {
					_ = os.WriteFile(filepath.Join(opts.Dir, "ok.flag"), []byte("ok"), 0o644)
				}
				resp = "done"
			case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
				role = "reviewer"
				mu.Lock()
				c := coderRuns
				mu.Unlock()
				if c == 2 {
					resp = "VERDICT: REQUEST_CHANGES\n- [ok.flag:1] [MAJOR] refine"
				} else {
					resp = "VERDICT: APPROVE\n- none"
				}
			default:
				resp = "answer"
			}
			mu.Lock()
			calls = append(calls, callRec{role: role, model: opts.Model, effort: opts.Effort})
			mu.Unlock()
			return runner.Result{
				ConversationID: "conv-" + role,
				Model:          opts.Model,
				Status:         "SUCCESS",
				Response:       resp,
				GotResult:      true,
				Usage:          &runner.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
			}, nil
		}

		// 1. ModeAsk under EconomyMode uses fast-m + low effort.
		if err := h.e.RunDirectPrompt(ModeAsk, "Explain layout", ""); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)

		// 2. Full loop under EconomyMode.
		if err := h.e.StartTask("Add ok.flag"); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.FinishDiscovery(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.Approve(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(5 * time.Second)

		mu.Lock()
		got := append([]callRec(nil), calls...)
		mu.Unlock()

		wantSeq := []callRec{
			{role: "quick", model: "fast-m", effort: "low"},       // ModeAsk
			{role: "interviewer", model: "fast-m", effort: "low"}, // Interview
			{role: "planner", model: "heavy-m", effort: "high"},   // Planner stays heavy (SPEC assembled locally, 0 LLM calls)
			{role: "coder", model: "fast-m", effort: "low"},       // Coder iter 1 (economy)
			{role: "coder", model: "fast-m", effort: "medium"},    // Coder iter 2 (FastFails == 1)
			{role: "reviewer", model: "heavy-m", effort: "high"},  // Reviewer stays heavy (REQUEST_CHANGES)
			{role: "coder", model: "heavy-m", effort: "high"},     // Coder iter 3 (escalated after review)
			{role: "reviewer", model: "heavy-m", effort: "high"},  // Reviewer stays heavy (APPROVE)
		}
		if len(got) != len(wantSeq) {
			t.Fatalf("call count = %d, want %d\ngot:  %+v\nwant: %+v", len(got), len(wantSeq), got, wantSeq)
		}
		for i, w := range wantSeq {
			if got[i] != w {
				t.Errorf("call[%d] = %+v, want %+v", i, got[i], w)
			}
		}
	})
}

func TestLoopTerminationSummariesAndDirectTurnLine(t *testing.T) {
	drainMsgs := func(ch chan Msg) []Msg {
		var out []Msg
		for {
			select {
			case m := <-ch:
				out = append(out, m)
			default:
				return out
			}
		}
	}

	t.Run("loop success writes efficiency to SUMMARY.md and MarkdownMsg", func(t *testing.T) {
		h := newHarness(t)
		h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			resp := "OK"
			switch {
			case strings.Contains(opts.Prompt, "WRITE THE FINAL SPEC"):
				resp = "# SPEC\nDo ok"
			case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
				resp = "Ready.\nSTATUS: READY"
			case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
				resp = "# PLAN\n1. Create ok.flag"
			case strings.Contains(opts.Prompt, "ROLE: CODER"):
				_ = os.WriteFile(filepath.Join(opts.Dir, "ok.flag"), []byte("ok"), 0o644)
				resp = "Created ok.flag"
			case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
				resp = "VERDICT: APPROVE\n- none"
			}
			return runner.Result{
				ConversationID: "c1",
				Model:          opts.Model,
				Status:         "SUCCESS",
				Response:       resp,
				GotResult:      true,
				Usage:          &runner.Usage{InputTokens: 400, OutputTokens: 100, TotalTokens: 500},
			}, nil
		}

		if err := h.e.StartTask("Do ok"); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.FinishDiscovery(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.Approve(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(5 * time.Second)

		summary := h.e.session().ReadDoc("SUMMARY.md")
		if !strings.Contains(summary, "Token Efficiency Summary") || !strings.Contains(summary, EfficiencyIrit) {
			t.Fatalf("expected efficiency summary in SUMMARY.md, got:\n%s", summary)
		}
		foundMD := false
		for _, m := range drainMsgs(h.msgs) {
			if md, ok := m.(MarkdownMsg); ok && strings.Contains(md.Body, "Token Efficiency Summary") {
				foundMD = true
			}
		}
		if !foundMD {
			t.Fatal("expected MarkdownMsg containing efficiency summary on success")
		}
	})

	t.Run("loop max_iter writes efficiency to SUMMARY.md and MarkdownMsg", func(t *testing.T) {
		h := newHarness(t)
		h.e.mu.Lock()
		h.e.cfg.MaxIter = 1
		h.e.mu.Unlock()
		h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			resp := "OK"
			switch {
			case strings.Contains(opts.Prompt, "WRITE THE FINAL SPEC"):
				resp = "# SPEC\nDo ok"
			case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
				resp = "Ready.\nSTATUS: READY"
			case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
				resp = "# PLAN\n1. Create ok.flag"
			case strings.Contains(opts.Prompt, "ROLE: CODER"):
				resp = "Forgot ok.flag"
			}
			return runner.Result{
				ConversationID: "c1",
				Model:          opts.Model,
				Status:         "SUCCESS",
				Response:       resp,
				GotResult:      true,
				Usage:          &runner.Usage{InputTokens: 400, OutputTokens: 100, TotalTokens: 500},
			}, nil
		}

		if err := h.e.StartTask("Do ok"); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.FinishDiscovery(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.Approve(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(5 * time.Second)

		if h.e.Snapshot().Status != StatusMaxIter {
			t.Fatalf("expected StatusMaxIter, got %q", h.e.Snapshot().Status)
		}
		summary := h.e.session().ReadDoc("SUMMARY.md")
		if !strings.Contains(summary, "MAX_ITER") || !strings.Contains(summary, "Token Efficiency Summary") {
			t.Fatalf("expected efficiency summary in max_iter SUMMARY.md, got:\n%s", summary)
		}
		foundMD := false
		for _, m := range drainMsgs(h.msgs) {
			if md, ok := m.(MarkdownMsg); ok && strings.Contains(md.Body, "Token Efficiency Summary") {
				foundMD = true
			}
		}
		if !foundMD {
			t.Fatal("expected MarkdownMsg containing efficiency summary on max_iter")
		}
	})

	t.Run("watchdog paused writes efficiency to SUMMARY.md and MarkdownMsg", func(t *testing.T) {
		h := newHarness(t)
		h.e.mu.Lock()
		h.e.cfg.MaxIter = 5
		h.e.mu.Unlock()
		h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			resp := "OK"
			switch {
			case strings.Contains(opts.Prompt, "WRITE THE FINAL SPEC"):
				resp = "# SPEC\nDo ok"
			case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"):
				resp = "Ready.\nSTATUS: READY"
			case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
				resp = "# PLAN\n1. Create ok.flag"
			case strings.Contains(opts.Prompt, "ROLE: CODER"):
				resp = "Still missing ok.flag"
			}
			return runner.Result{
				ConversationID: "c1",
				Model:          opts.Model,
				Status:         "SUCCESS",
				Response:       resp,
				GotResult:      true,
				Usage:          &runner.Usage{InputTokens: 400, OutputTokens: 100, TotalTokens: 500},
			}, nil
		}

		if err := h.e.StartTask("Do ok"); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.FinishDiscovery(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)
		if err := h.e.Approve(); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(5 * time.Second)

		if h.e.Snapshot().Status != StatusPaused {
			t.Fatalf("expected StatusPaused from watchdog, got %q", h.e.Snapshot().Status)
		}
		summary := h.e.session().ReadDoc("SUMMARY.md")
		if !strings.Contains(summary, "PAUSED") || !strings.Contains(summary, "Token Efficiency Summary") {
			t.Fatalf("expected efficiency summary in paused SUMMARY.md, got:\n%s", summary)
		}
		foundMD := false
		for _, m := range drainMsgs(h.msgs) {
			if md, ok := m.(MarkdownMsg); ok && strings.Contains(md.Body, "Token Efficiency Summary") {
				foundMD = true
			}
		}
		if !foundMD {
			t.Fatal("expected MarkdownMsg containing efficiency summary on watchdog pause")
		}
	})

	t.Run("DIRECT and ASK emit 1-line efficiency, cap SPEC/PLAN, and compress bashCtx", func(t *testing.T) {
		h := newHarness(t)
		// Attach a session with oversized SPEC.md & PLAN.md so we verify capping.
		s, err := NewSession(h.e.Repo(), "big docs", 5)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.WriteDoc("SPEC.md", strings.Repeat("S", capSpec+5000))
		_ = s.WriteDoc("PLAN.md", strings.Repeat("P", capPlan+5000))
		// Prior loop failed attempts must NOT bleed into single-turn DIRECT/ASK scoring.
		s.RecordAttempt(IterAttempt{Iter: 1, Outcome: "verify_fail"})
		s.RecordAttempt(IterAttempt{Iter: 2, Outcome: "verify_fail"})
		h.e.mu.Lock()
		h.e.sess = s
		h.e.mu.Unlock()

		// Add noisy bash context with repeated lines that CompressOutput collapses.
		noisyBash := strings.Repeat("ok  \torbit/internal/foo\t0.01s\n", 80)
		h.e.AddBashContext("go test ./...", noisyBash)

		var capturedPrompt string
		h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			capturedPrompt = opts.Prompt
			return runner.Result{
				ConversationID: "conv-direct",
				Model:          opts.Model,
				Status:         "SUCCESS",
				Response:       "Done.",
				GotResult:      true,
				Usage:          &runner.Usage{InputTokens: 300, OutputTokens: 100, ThinkingTokens: 50, TotalTokens: 450},
			}, nil
		}

		if err := h.e.RunDirectPrompt(ModeDirect, "Quick fix", ""); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)

		if strings.Contains(capturedPrompt, strings.Repeat("S", capSpec+1000)) {
			t.Fatal("expected SPEC.md to be capped in RunDirectPrompt")
		}
		if strings.Contains(capturedPrompt, strings.Repeat("P", capPlan+1000)) {
			t.Fatal("expected PLAN.md to be capped in RunDirectPrompt")
		}
		if strings.Contains(capturedPrompt, strings.Repeat("ok  \torbit/internal/foo\t0.01s\n", 40)) {
			t.Fatal("expected bashCtx to be compressed in RunDirectPrompt")
		}

		foundDirectLine := false
		for _, m := range drainMsgs(h.msgs) {
			if im, ok := m.(InfoMsg); ok && strings.Contains(im.Text, "⚡ Tokens: 450") && strings.Contains(im.Text, "IRIT (100/100)") {
				foundDirectLine = true
			}
		}
		if !foundDirectLine {
			t.Fatal("expected 1-line efficiency InfoMsg for DIRECT turn")
		}

		// ASK turn with BOROS usage should emit LWarn with Tip.
		h.e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
			return runner.Result{
				ConversationID: "conv-ask",
				Model:          opts.Model,
				Status:         "SUCCESS",
				Response:       "Answer.",
				GotResult:      true,
				Usage:          &runner.Usage{InputTokens: 40_000, OutputTokens: 200, ThinkingTokens: 50_000, TotalTokens: 90_200},
			}, nil
		}
		if err := h.e.RunDirectPrompt(ModeAsk, "Explain everything", ""); err != nil {
			t.Fatal(err)
		}
		h.e.WaitIdle(3 * time.Second)

		foundAskBoros := false
		for _, m := range drainMsgs(h.msgs) {
			if im, ok := m.(InfoMsg); ok && im.Level == LWarn && strings.Contains(im.Text, EfficiencyBoros) && strings.Contains(im.Text, "Tip:") {
				foundAskBoros = true
			}
		}
		if !foundAskBoros {
			t.Fatal("expected LWarn 1-line BOROS InfoMsg with Tip for ASK turn")
		}
	})
}

func TestReviewStepDeltaDiffOnReReview(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	runGit("init")
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "small.go"), []byte("package p\nfunc f() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), []byte("example.com/a v1.0.0 h1:base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	// Make total working-tree diff exceed capDiff (36KB) and include a compressible lockfile change.
	bigPayload := strings.Repeat("line-of-iter1-change-0123456789abcdef\n", 1400)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(bigPayload), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), []byte(strings.Repeat("example.com/a v1.0.1 h1:deadbeefdeadbeef\n", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Untracked files present at snapshot time (must NOT become phantom deletions in delta diff).
	if err := os.WriteFile(filepath.Join(dir, "untracked_same.go"), []byte("package p\nfunc keep() int { return 10 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked_edit.go"), []byte("package p\nfunc edit() int { return 10 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	cfg.HeavyModel = "heavy-m"
	cfg.FastModel = "fast-m"
	cfg.HeavyChain = []string{"heavy-m"}
	cfg.FastChain = []string{"fast-m"}
	e := New(dir, cfg)
	t.Cleanup(e.Shutdown)

	s, err := NewSession(e.Repo(), "delta test", 5)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.WriteDoc("SPEC.md", "# SPEC\nTest")
	_ = s.WriteDoc("PLAN.md", "# PLAN\nTest")
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	var capturedPrompt string
	e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		capturedPrompt = opts.Prompt
		return runner.Result{
			Model:     opts.Model,
			Status:    "SUCCESS",
			Response:  "VERDICT: APPROVE\n- none",
			GotResult: true,
			Usage:     &runner.Usage{TotalTokens: 100},
		}, nil
	}

	// Simulate clean CI environment without global git user.name/user.email.
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "empty-gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.useConfigOnly")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")

	// Case 1: iter 2 with pre-iter snapshot -> should send delta diff vs snapshot.
	snapHash, err := CreateGitSnapshot(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	s.RecordSnapshot(SnapshotMeta{Iter: 2, Hash: snapHash, CreatedAt: time.Now()})

	// Modify tracked small.go and untracked_edit.go in iter 2; leave untracked_same.go untouched.
	if err := os.WriteFile(filepath.Join(dir, "small.go"), []byte("package p\nfunc f() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked_edit.go"), []byte("package p\nfunc edit() int { return 20 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	verdict, _, err := e.reviewStep(context.Background(), 2)
	if err != nil || verdict != VerdictApprove {
		t.Fatalf("reviewStep(iter 2) failed: verdict=%q err=%v", verdict, err)
	}
	if !strings.Contains(capturedPrompt, "iteration 2 delta vs pre-iter snapshot") {
		t.Fatalf("expected delta snapshot diff header in iter 2 review prompt")
	}
	if !strings.Contains(capturedPrompt, "return 2") {
		t.Fatalf("expected iter 2 small.go delta hunk in prompt")
	}
	if !strings.Contains(capturedPrompt, "return 20") {
		t.Fatalf("expected iter 2 untracked_edit.go delta hunk in prompt")
	}
	if strings.Contains(capturedPrompt, "deleted file mode") {
		t.Fatalf("untracked files in snapshot must NOT appear as phantom deletions in delta diff:\n%s", capturedPrompt)
	}
	if strings.Contains(capturedPrompt, "diff --git a/untracked_same.go") {
		t.Fatalf("unchanged untracked_same.go must NOT appear in delta diff:\n%s", capturedPrompt)
	}
	// Verify real .git/index was not touched (untracked files remain untracked).
	untracked := Untracked(dir)
	if len(untracked) != 2 {
		t.Fatalf("expected real .git/index untouched with 2 untracked files, got %v", untracked)
	}
	// Delta branch discarded the full diff (which had go.sum), so RTK savings should NOT count go.sum yet.
	if savedAfterDelta := e.SessionTelemetrySnapshot().RTKSavedBytes; savedAfterDelta != 0 {
		t.Fatalf("expected 0 RTKSavedBytes for delta without lockfile changes (no double-count), got %d", savedAfterDelta)
	}

	// Case 2: iter 3 without snapshot -> safe fallback to full compressed GitDiff without error.
	capturedPrompt = ""
	verdict, _, err = e.reviewStep(context.Background(), 3)
	if err != nil || verdict != VerdictApprove {
		t.Fatalf("reviewStep(iter 3 no snapshot) failed: verdict=%q err=%v", verdict, err)
	}
	if !strings.Contains(capturedPrompt, "# GIT DIFF (working tree vs HEAD)") {
		t.Fatalf("expected fallback to full working-tree diff header when snapshot missing")
	}
	if savedAfterFull := e.SessionTelemetrySnapshot().RTKSavedBytes; savedAfterFull <= 0 {
		t.Fatalf("expected positive RTKSavedBytes when full diff with go.sum is used, got %d", savedAfterFull)
	}
}

func TestConfigNormalizeAutoCompactAndEconomyBackwardCompat(t *testing.T) {
	t.Run("legacy config without economy_mode or auto_compact_pct gets defaults", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		t.Setenv("ORBIT_CONFIG", cfgPath)
		legacy := "heavy_model = \"m-heavy\"\nfast_model = \"m-fast\"\nauto_compact_pct = 0\n"
		if err := os.WriteFile(cfgPath, []byte(legacy), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfigWithErr(false)
		if err != nil {
			t.Fatalf("LoadConfigWithErr failed: %v", err)
		}
		if cfg.AutoCompactPct != 75 {
			t.Fatalf("AutoCompactPct = %d, want 75", cfg.AutoCompactPct)
		}
		if cfg.EconomyMode {
			t.Fatalf("EconomyMode = true, want false")
		}
		if cfg.HeavyModel != "m-heavy" || cfg.FastModel != "m-fast" {
			t.Fatalf("other fields clobbered: %+v", cfg)
		}
	})

	t.Run("explicit auto_compact_pct and economy_mode preserved", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		t.Setenv("ORBIT_CONFIG", cfgPath)
		custom := "auto_compact_pct = 90\neconomy_mode = true\n"
		if err := os.WriteFile(cfgPath, []byte(custom), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfigWithErr(false)
		if err != nil {
			t.Fatalf("LoadConfigWithErr failed: %v", err)
		}
		if cfg.AutoCompactPct != 90 {
			t.Fatalf("AutoCompactPct = %d, want 90", cfg.AutoCompactPct)
		}
		if !cfg.EconomyMode {
			t.Fatalf("EconomyMode = false, want true")
		}
	})
}

func TestPhaseModelOverrides(t *testing.T) {
	cfg := DefaultConfig()
	cfg.HeavyModel = "heavy-m"
	cfg.FastModel = "fast-m"
	cfg.HeavyChain = []string{"heavy-m", "heavy-fallback"}

	if got := cfg.EffectivePlannerModel(); got != "heavy-m" {
		t.Fatalf("EffectivePlannerModel default = %q, want heavy-m", got)
	}
	cfg.SetPlannerModel("gpt-astra")
	if got := cfg.EffectivePlannerModel(); got != "gpt-astra" {
		t.Fatalf("EffectivePlannerModel override = %q, want gpt-astra", got)
	}
	chain := cfg.EffectivePlannerChain()
	if len(chain) < 2 || chain[0] != "gpt-astra" || chain[1] != "heavy-m" {
		t.Fatalf("EffectivePlannerChain = %v, want [gpt-astra heavy-m ...]", chain)
	}

	// CoderModel overrides PickModelForConfig even in EconomyMode or verify failure.
	cfg.EconomyMode = true
	cfg.SetCoderModel("hydrogen")
	s := &Session{CompletedIter: 1, LastFailure: "verify", FastFails: 0}
	m, reason, isFast := PickModelForConfig(s, cfg)
	if m != "hydrogen" || isFast || reason != reasonCoderExplicit {
		t.Fatalf("PickModelForConfig with CoderModel = (%q, %q, %v), want (hydrogen, %q, false)", m, reason, isFast, reasonCoderExplicit)
	}

	// Engine.SetPhaseModels persists and resets via "default".
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	h := newHarness(t)
	if err := h.e.SetPhaseModels("gpt-astra", "hydrogen"); err != nil {
		t.Fatalf("SetPhaseModels: %v", err)
	}
	gotCfg := h.e.Config()
	if gotCfg.PlannerModel != "gpt-astra" || gotCfg.CoderModel != "hydrogen" {
		t.Fatalf("got planner=%q coder=%q, want gpt-astra / hydrogen", gotCfg.PlannerModel, gotCfg.CoderModel)
	}
	if err := h.e.SetPhaseModels("default", "-"); err != nil {
		t.Fatalf("SetPhaseModels reset: %v", err)
	}
	gotCfg = h.e.Config()
	if gotCfg.PlannerModel != "" || gotCfg.CoderModel != "" {
		t.Fatalf("after reset got planner=%q coder=%q, want empty", gotCfg.PlannerModel, gotCfg.CoderModel)
	}
}

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/verifier"
)

// ---- helpers -------------------------------------------------------------

type fakeAgyState struct {
	mu             sync.Mutex
	counts         map[string]int
	calls          []string
	rateLimitFirst bool
	rateLimitModel string
}

func (f *fakeAgyState) run(_ context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
	role := ""
	switch {
	case strings.Contains(opts.Prompt, "WRITE THE FINAL SPEC"):
		role = "spec"
	case strings.Contains(opts.Prompt, "ROLE: INTERVIEWER"), strings.Contains(opts.Prompt, "ROLE: GOAL INTERVIEWER"):
		role = "interviewer"
	case strings.Contains(opts.Prompt, "ROLE: PLANNER"):
		role = "planner"
	case strings.Contains(opts.Prompt, "ROLE: CODER"):
		role = "coder"
	case strings.Contains(opts.Prompt, "ROLE: REVIEWER"):
		role = "reviewer"
	case opts.Conversation != "":
		role = strings.TrimPrefix(opts.Conversation, "conv-")
	}

	f.mu.Lock()
	if f.counts == nil {
		f.counts = map[string]int{}
	}
	f.counts[role]++
	count := f.counts[role]
	f.calls = append(f.calls, fmt.Sprintf("%s %s conv=%s", role, opts.Model, opts.Conversation))
	rlFirst := f.rateLimitFirst
	rlModel := f.rateLimitModel
	f.mu.Unlock()

	id := "conv-" + role
	if role == "spec" {
		id = "conv-interviewer"
	}

	var lines []any
	lines = append(lines, map[string]any{"event": "init", "conversation_id": id, "init": map[string]any{}})

	var resp string
	switch role {
	case "interviewer":
		if count == 1 {
			resp = "1. Apa tujuannya?\n2. Edge case?"
		} else {
			resp = "Sip.\nSTATUS: READY"
		}
	case "spec":
		resp = "Berikut spec:\n# SPEC\n## Tujuan\nBuat ok.flag"
	case "planner":
		resp = "# PLAN\n## Ringkasan\nBuat file ok.flag\n"
	case "coder":
		if (rlFirst && count == 1) || (rlModel != "" && rlModel == opts.Model) {
			ev := runner.Event{Kind: runner.KindStderr, Text: "Error: 429 RESOURCE_EXHAUSTED: quota exceeded for " + opts.Model}
			if onEvent != nil {
				onEvent(ev)
			}
			return runner.Result{Model: opts.Model, ExitCode: 1, Stderr: []string{ev.Text}}, fmt.Errorf("agy gagal (exit=1): %s", ev.Text)
		}
		lines = append(lines, map[string]any{"event": "step_update", "step_update": map[string]any{
			"step_index": 2, "state": "ACTIVE", "step_type": "tool", "tool_name": "write_file",
			"tool_info": map[string]any{"name": "write_file", "parameters": map[string]any{"Path": "ok.flag"}}}})
		if count >= 2 { // first attempt "forgets" the file so gate 1 fails
			if err := os.WriteFile(filepath.Join(opts.Dir, "ok.flag"), []byte("ok"), 0o644); err != nil {
				return runner.Result{}, err
			}
		}
		lines = append(lines, map[string]any{"event": "step_update", "step_update": map[string]any{
			"step_index": 2, "state": "DONE", "step_type": "tool", "tool_name": "write_file"}})
		resp = fmt.Sprintf("Iterasi coder %d selesai.", count)
	case "reviewer":
		if count == 1 {
			resp = "VERDICT: REQUEST_CHANGES\n- [ok.flag:1] [MAJOR] kurang test — tambahkan"
		} else {
			resp = "**VERDICT: APPROVE**\n- none"
		}
	default:
		resp = "OK"
	}

	lines = append(lines,
		map[string]any{"event": "step_update", "step_update": map[string]any{
			"conversation_id": id, "step_index": 3, "state": "DONE", "step_type": "agent_response", "text_delta": resp}},
		map[string]any{"event": "result", "result": map[string]any{
			"conversation_id": id, "status": "SUCCESS", "response": resp,
			"usage": map[string]any{"total_tokens": 10}}},
	)

	for _, obj := range lines {
		raw, _ := json.Marshal(obj)
		for _, ev := range runner.ParseLine(raw) {
			if onEvent != nil {
				onEvent(ev)
			}
		}
	}
	return runner.Result{
		ConversationID: id,
		Model:          opts.Model,
		Status:         "SUCCESS",
		Response:       resp,
		GotResult:      true,
		Usage:          &runner.Usage{TotalTokens: 10},
	}, nil
}

type harness struct {
	t    *testing.T
	e    *Engine
	repo string
	fake *fakeAgyState
	msgs chan Msg
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	repo := t.TempDir()
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_VERIFY", "test -f ok.flag")
	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	cfg.HeavyModel = "heavy-m"
	cfg.FastModel = "fast-m"
	cfg.HeavyChain = []string{"heavy-m"}
	cfg.FastChain = []string{"fast-m"}
	cfg.IterDelaySec = 0
	e := New(repo, cfg)
	fake := &fakeAgyState{}
	e.sleepFunc = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	e.runFunc = fake.run
	h := &harness{t: t, e: e, repo: repo, fake: fake, msgs: make(chan Msg, 10000)}
	go func() {
		for m := range e.Events() {
			h.msgs <- m
		}
	}()
	t.Cleanup(e.Shutdown)
	return h
}

func (h *harness) waitAwait(mode InputMode) []Msg {
	h.t.Helper()
	var seen []Msg
	timeout := time.After(20 * time.Second)
	for {
		select {
		case m := <-h.msgs:
			seen = append(seen, m)
			if a, ok := m.(AwaitMsg); ok && a.Mode == mode {
				h.e.WaitIdle(5 * time.Second)
				return seen
			}
		case <-timeout:
			var kinds []string
			for _, m := range seen {
				kinds = append(kinds, fmt.Sprintf("%T%+v", m, m))
			}
			h.t.Fatalf("timeout waiting for await mode %d; seen:\n%s", mode, strings.Join(kinds, "\n"))
		}
	}
}

func (h *harness) calls() string {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	return strings.Join(h.fake.calls, "\n")
}

// ---- end-to-end ------------------------------------------------------------

func TestEndToEndLoop(t *testing.T) {
	h := newHarness(t)
	if err := h.e.StartTask("buat ok.flag"); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitDiscovery)
	if err := h.e.Reply("tujuannya file ok.flag"); err != nil {
		t.Fatal(err)
	}
	msgs := h.waitAwait(AwaitDiscovery)
	if a := msgs[len(msgs)-1].(AwaitMsg); !strings.Contains(a.Hint, "complete") {
		t.Fatalf("expected READY hint, got %q", a.Hint)
	}
	if err := h.e.FinishDiscovery(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitApproval)
	s := h.e.session()
	if !strings.HasPrefix(s.ReadDoc("SPEC.md"), "# SPEC") || !strings.HasPrefix(s.ReadDoc("PLAN.md"), "# PLAN") {
		t.Fatalf("docs not written: %q / %q", s.ReadDoc("SPEC.md"), s.ReadDoc("PLAN.md"))
	}
	// Zero repo clutter: the target repo must contain nothing from orbit.
	if ents, _ := os.ReadDir(h.repo); len(ents) != 0 {
		t.Fatalf("repo cluttered: %v", ents)
	}
	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	s = h.e.session()
	if s.Status != StatusSuccess || s.Verdict != VerdictApprove || s.CompletedIter != 3 {
		t.Fatalf("unexpected final state: status=%s verdict=%s iter=%d\ncalls:\n%s", s.Status, s.Verdict, s.CompletedIter, h.calls())
	}
	// iter1 heavy (verify FAIL) → iter2 fast (verify PASS, review REQUEST_CHANGES) → iter3 heavy → APPROVE
	var coderModels []string
	for _, ln := range strings.Split(h.calls(), "\n") {
		if strings.HasPrefix(ln, "coder ") {
			coderModels = append(coderModels, strings.Fields(ln)[1])
		}
	}
	if strings.Join(coderModels, ",") != "heavy-m,fast-m,heavy-m" {
		t.Fatalf("coder models = %v\n%s", coderModels, h.calls())
	}
	// interviewer follow-up must reuse the conversation
	if !strings.Contains(h.calls(), "interviewer heavy-m conv=conv-interviewer") {
		t.Fatalf("interviewer conversation not reused:\n%s", h.calls())
	}
	for _, f := range []string{"state.json", "SPEC.md", "PLAN.md", "SUMMARY.md", "logs/iter-01-verify.log", "logs/iter-03-review.md"} {
		if _, err := os.Stat(filepath.Join(s.Dir(), f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
}

func TestRateLimitPausesAndResumes(t *testing.T) {
	h := newHarness(t)
	h.fake.mu.Lock()
	h.fake.rateLimitFirst = true
	h.fake.mu.Unlock()
	_ = h.e.StartTask("x")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)
	_ = h.e.Approve()
	msgs := h.waitAwait(AwaitIdle)
	s := h.e.session()
	if s.Status != StatusPaused || s.Phase != PhaseCode || s.CompletedIter != 0 {
		t.Fatalf("expected paused in CODE at iter 0, got status=%s phase=%s iter=%d", s.Status, s.Phase, s.CompletedIter)
	}
	found := false
	for _, m := range msgs {
		if i, ok := m.(InfoMsg); ok && strings.Contains(i.Text, "/resume") {
			found = true
		}
	}
	if !found {
		t.Fatal("user was not told about /resume")
	}
	list := h.e.Sessions()
	if len(list) != 1 || list[0].ID != s.ID {
		t.Fatalf("session list = %v", list)
	}
	if err := h.e.Resume(s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	s = h.e.session()
	if s.Status != StatusSuccess {
		t.Fatalf("resume did not finish: %s (%s)\n%s", s.Status, s.PauseReason, h.calls())
	}
}

func TestModelFallbackChain(t *testing.T) {
	h := newHarness(t)
	h.e.mu.Lock()
	h.e.cfg.HeavyChain = []string{"heavy-m", "heavy-backup"}
	h.e.cfg.normalize()
	h.e.mu.Unlock()
	h.fake.mu.Lock()
	h.fake.rateLimitModel = "heavy-m"
	h.fake.mu.Unlock()

	_ = h.e.StartTask("fallback test")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)
	_ = h.e.Approve()
	msgs := h.waitAwait(AwaitIdle)

	s := h.e.session()
	if s.Status != StatusSuccess {
		t.Fatalf("expected fallback chain to succeed without pausing, got status=%s (%s)\ncalls:\n%s", s.Status, s.PauseReason, h.calls())
	}
	sawFallback := false
	for _, m := range msgs {
		if info, ok := m.(InfoMsg); ok && strings.Contains(info.Text, "falling back automatically to heavy-backup") {
			sawFallback = true
		}
	}
	if !sawFallback {
		t.Fatal("expected fallback info message in UI stream")
	}
	if !strings.Contains(h.calls(), "coder heavy-backup") {
		t.Fatalf("expected coder to run with heavy-backup:\n%s", h.calls())
	}
}

func TestInterruptKillsAndCheckpoints(t *testing.T) {
	h := newHarness(t)
	// Replace agy with a real hanging subprocess.
	script := filepath.Join(t.TempDir(), "agy")
	_ = os.WriteFile(script, []byte("#!/bin/sh\necho '{\"event\":\"init\",\"conversation_id\":\"c\"}'\nsleep 300\n"), 0o755)
	h.e.mu.Lock()
	h.e.providerBin = script
	h.e.runFunc = runner.Run
	h.e.mu.Unlock()
	_ = h.e.StartTask("x")
	time.Sleep(150 * time.Millisecond)
	if !h.e.Interrupt() {
		t.Fatal("interrupt reported nothing running")
	}
	h.waitAwait(AwaitDiscovery)
	if h.e.Busy() {
		t.Fatal("still busy after interrupt")
	}
}

// ---- unit tests ----------------------------------------------------------

func TestParseVerdict(t *testing.T) {
	cases := []struct{ in, want string }{
		{"VERDICT: APPROVE\n- none", VerdictApprove},
		{"**VERDICT: REQUEST_CHANGES**\n- [a.go:1] [MAJOR] x", VerdictRequestChanges},
		{"\n\nVerdict: approve\n", VerdictApprove},
		{"VERDICT: APPROVE\n- [a.go:3] [BLOCKER] sql injection", VerdictRequestChanges},
		{"Looks fine to me", VerdictUnknown},
		{"intro\nVERDICT: REQUEST CHANGES", VerdictRequestChanges},
	}
	for _, c := range cases {
		if got, _ := ParseVerdict(c.in); got != c.want {
			t.Errorf("%q => %s want %s", c.in, got, c.want)
		}
	}
}

func TestRateLimitDetection(t *testing.T) {
	yes := []string{"Error 429", "RESOURCE_EXHAUSTED", "rate limit exceeded", "Quota exceeded for model", "Too Many Requests", "You have exceeded your daily quota"}
	no := []string{"warning: --mode auto is not available for this account", "all good", "quotation"}
	for _, s := range yes {
		if !LooksRateLimited(s) {
			t.Errorf("should detect %q", s)
		}
	}
	for _, s := range no {
		if LooksRateLimited(s) {
			t.Errorf("false positive %q", s)
		}
	}
	// A successful run that *talks about* rate limits must not pause.
	ok := runner.Result{GotResult: true, Status: "SUCCESS", Response: "implemented rate limit 429 handler"}
	if IsRateLimited(ok, nil) {
		t.Fatal("false positive on successful response")
	}
	bad := runner.Result{ExitCode: 1, Stderr: []string{"429 Too Many Requests"}}
	if !IsRateLimited(bad, fmt.Errorf("x")) {
		t.Fatal("missed stderr rate limit")
	}
}

func TestPickModel(t *testing.T) {
	s := &Session{}
	if m, _, _ := PickModel(s, "H", "F"); m != "H" {
		t.Fatal("iter1 must be heavy")
	}
	s.CompletedIter, s.LastFailure = 1, "verify"
	if m, _, _ := PickModel(s, "H", "F"); m != "F" {
		t.Fatal("verify fix must be fast")
	}
	s.FastFails = 2
	if m, _, _ := PickModel(s, "H", "F"); m != "H" {
		t.Fatal("2 fast fails must escalate")
	}
	s.FastFails, s.LastFailure = 0, "review"
	if m, _, _ := PickModel(s, "H", "F"); m != "H" {
		t.Fatal("review findings must use heavy")
	}
}

func TestNeedsFreshConversation(t *testing.T) {
	s := &Session{ConvCoder: "c"}
	want := map[int]bool{2: false, 3: false, 4: true, 5: false, 7: true}
	for iter, w := range want {
		if got := NeedsFreshConversation(s, iter, 3); got != w {
			t.Errorf("iter %d: got %v want %v", iter, got, w)
		}
	}
	if !NeedsFreshConversation(&Session{}, 2, 3) {
		t.Error("no conversation → fresh")
	}
}

func TestExtractDoc(t *testing.T) {
	if got := ExtractDoc("Sure!\n# PLAN\n## A\n", "# PLAN"); got != "# PLAN\n## A" {
		t.Fatalf("%q", got)
	}
	if got := ExtractDoc("```markdown\n# SPEC\nx\n```", "# SPEC"); got != "# SPEC\nx" {
		t.Fatalf("%q", got)
	}
	if got := ExtractDoc("no heading", "# PLAN"); !strings.HasPrefix(got, "# PLAN\n\nno heading") {
		t.Fatalf("%q", got)
	}
}

func TestSessionPersistence(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	repo := DetectRepo(t.TempDir())
	s, err := NewSession(repo, "task", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.Status = StatusPaused
	s.CompletedIter = 2
	_ = s.Save()
	_ = s.WriteDoc("SPEC.md", "# SPEC")
	got, err := LoadSession(repo, s.ID)
	if err != nil || got.CompletedIter != 2 || got.ReadDoc("SPEC.md") != "# SPEC\n" {
		t.Fatalf("load: %v %+v", err, got)
	}
	if !strings.HasPrefix(got.Dir(), filepath.Join(DataDir(), "sessions", repo.Hash)) {
		t.Fatalf("dir %s", got.Dir())
	}
	if n := len(ListSessions(repo, true)); n != 1 {
		t.Fatalf("list = %d", n)
	}
	got.Status = StatusSuccess
	_ = got.Save()
	if n := len(ListSessions(repo, true)); n != 0 {
		t.Fatalf("finished session should be hidden, got %d", n)
	}
}

func TestConfigTOMLAndRepoOverrides(t *testing.T) {
	home := t.TempDir()
	cfgFile := filepath.Join(home, "config", "orbit", "config.toml")
	t.Setenv("ORBIT_HOME", filepath.Join(home, "data"))
	t.Setenv("ORBIT_CONFIG", cfgFile)
	t.Setenv("ORBIT_VERIFY", "")

	// First run generates default config.toml.
	cfg := LoadConfig()
	if cfg.HeavyModel == "" || len(cfg.EffectiveHeavyChain()) == 0 {
		t.Fatalf("expected default models, got %+v", cfg)
	}
	if cfg.CoderMode != "accept-edits" || !cfg.SkipPermissions {
		t.Fatalf("expected default CoderMode=accept-edits and SkipPermissions=true, got mode=%q skip=%v", cfg.CoderMode, cfg.SkipPermissions)
	}
	if _, err := os.Stat(cfgFile); err != nil {
		t.Fatalf("expected config.toml auto-generated at %s: %v", cfgFile, err)
	}

	// Write custom TOML with per-repo verify_cmd and custom chains.
	repoDir := t.TempDir()
	tomlBody := fmt.Sprintf(`
heavy_model = "custom-heavy"
fast_model = "custom-fast"
heavy_chain = ["custom-heavy", "backup-heavy"]
fast_chain = ["custom-fast", "backup-fast"]
max_iter = 7

[repos.%q]
verify_cmd = "echo custom-ok"
`, repoDir)
	if err := os.WriteFile(cfgFile, []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded := LoadConfig()
	if loaded.MaxIter != 7 || loaded.HeavyModel != "custom-heavy" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
	if strings.Join(loaded.EffectiveHeavyChain(), ",") != "custom-heavy,backup-heavy" {
		t.Fatalf("unexpected heavy chain: %v", loaded.EffectiveHeavyChain())
	}
	if strings.Join(loaded.EffectiveFastChain(), ",") != "custom-fast,backup-fast" {
		t.Fatalf("unexpected fast chain: %v", loaded.EffectiveFastChain())
	}

	eng := New(repoDir, loaded)
	defer eng.Shutdown()
	if cmds := eng.VerifyPlan().Commands(); !strings.Contains(cmds, "echo custom-ok") {
		t.Fatalf("per-repo verify_cmd not applied: %q", cmds)
	}
}

func TestLoadRepoConventions(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "AGENTS.md"), []byte("Rule A: always test"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "CLAUDE.md"), []byte("Rule B: keep clean"), 0o644); err != nil {
		t.Fatal(err)
	}
	conv := LoadRepoConventions(DetectRepo(repoDir))
	if !strings.Contains(conv, "AGENTS.md") || !strings.Contains(conv, "Rule A: always test") {
		t.Fatalf("AGENTS.md missing from conventions:\n%s", conv)
	}
	if !strings.Contains(conv, "CLAUDE.md") || !strings.Contains(conv, "Rule B: keep clean") {
		t.Fatalf("CLAUDE.md missing from conventions:\n%s", conv)
	}
}

func TestGitSnapshotAndRewind(t *testing.T) {
	repoDir := t.TempDir()
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))

	runGit := func(args ...string) string {
		t.Helper()
		out, err := gitOut(repoDir, args...)
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, out)
		}
		return out
	}
	if err := os.WriteFile(filepath.Join(repoDir, "main.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Tester")
	runGit("add", "main.txt")
	runGit("commit", "-m", "init")

	// Modify tracked file + add an untracked file before snapshot 1.
	if err := os.WriteFile(filepath.Join(repoDir, "main.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "iter1.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hash1, err := CreateGitSnapshot(repoDir, 1)
	if err != nil || hash1 == "" {
		t.Fatalf("CreateGitSnapshot failed: %v hash=%q", err, hash1)
	}
	// Must not pollute git log, git stash list, or staged index.
	if cnt := runGit("rev-list", "--count", "HEAD"); cnt != "1" {
		t.Fatalf("HEAD commit count changed: %s", cnt)
	}
	if stashes := runGit("stash", "list"); stashes != "" {
		t.Fatalf("git stash list polluted: %q", stashes)
	}
	if staged := runGit("diff", "--cached", "--name-only"); staged != "" {
		t.Fatalf("real git index polluted: %q", staged)
	}

	// Simulate messy iteration 1 edits: overwrite main.txt, delete iter1.txt, add nested file.
	_ = os.WriteFile(filepath.Join(repoDir, "main.txt"), []byte("broken\n"), 0o644)
	_ = os.Remove(filepath.Join(repoDir, "iter1.txt"))
	_ = os.MkdirAll(filepath.Join(repoDir, "nested/sub"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, "nested/sub/junk.txt"), []byte("junk"), 0o644)

	eng := New(repoDir, LoadConfig())
	defer eng.Shutdown()
	s, err := NewSession(eng.Repo(), "rewind test", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.RecordSnapshot(SnapshotMeta{Iter: 1, Hash: hash1, DiffStat: "main.txt | 1 +", CreatedAt: time.Now()})
	_ = s.Save()
	eng.mu.Lock()
	eng.sess = s
	eng.mu.Unlock()

	if err := eng.Rewind(1); err != nil {
		t.Fatalf("Rewind failed: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(repoDir, "main.txt"))
	if string(b) != "v2\n" {
		t.Fatalf("main.txt = %q, want v2\\n", string(b))
	}
	b2, err := os.ReadFile(filepath.Join(repoDir, "iter1.txt"))
	if err != nil || string(b2) != "keep\n" {
		t.Fatalf("iter1.txt not restored: err=%v body=%q", err, string(b2))
	}
	if _, err := os.Stat(filepath.Join(repoDir, "nested/sub/junk.txt")); !os.IsNotExist(err) {
		t.Fatalf("junk file should have been removed on rewind")
	}
	if _, err := os.Stat(filepath.Join(repoDir, "nested")); !os.IsNotExist(err) {
		t.Fatalf("empty nested dir should have been pruned")
	}
}

func TestListRepoFilesRespectsIgnores(t *testing.T) {
	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, "src"), 0o755)
	_ = os.MkdirAll(filepath.Join(repoDir, "vendor/pkg"), 0o755)
	_ = os.MkdirAll(filepath.Join(repoDir, "node_modules/x"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, "src/app.go"), []byte("package src"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "vendor/pkg/a.go"), []byte("package pkg"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "node_modules/x/index.js"), []byte(""), 0o644)

	files := ListRepoFiles(repoDir, false)
	joined := strings.Join(files, ",")
	if !strings.Contains(joined, "src/app.go") {
		t.Fatalf("missing src/app.go in %v", files)
	}
	if strings.Contains(joined, "vendor") || strings.Contains(joined, "node_modules") {
		t.Fatalf("ignored dirs leaked into file list: %v", files)
	}
}

func TestSteeringQueueInjection(t *testing.T) {
	h := newHarness(t)
	_ = h.e.StartTask("steering test")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)

	if n := h.e.EnqueueSteering("pakai nama variabel camelCase"); n != 1 {
		t.Fatalf("queue len = %d", n)
	}
	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	msgs := h.waitAwait(AwaitIdle)
	s := h.e.session()
	if s.Status != StatusSuccess {
		t.Fatalf("expected success, got %s", s.Status)
	}
	if h.e.SteeringLen() != 0 {
		t.Fatalf("steering queue not drained: %d", h.e.SteeringLen())
	}
	sawInject := false
	for _, m := range msgs {
		if i, ok := m.(InfoMsg); ok && strings.Contains(i.Text, "Injecting 1 steering instruction(s)") {
			sawInject = true
		}
	}
	if !sawInject {
		t.Fatal("expected steering injection info message")
	}
}

func TestCompactAndHandoff(t *testing.T) {
	h := newHarness(t)
	s, err := NewSession(h.e.Repo(), "compact test", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.ConvCoder = "conv-old"
	s.LastFeedback = "tests failed on Foo"
	s.RecordAttempt(IterAttempt{Iter: 1, Model: "fast-m", Outcome: "verify_fail", Summary: "TestFoo failed", ErrHash: "abcdef1234567890"})
	_ = s.Save()
	h.e.mu.Lock()
	h.e.sess = s
	h.e.mu.Unlock()

	if err := h.e.Compact(); err != nil {
		t.Fatalf("Compact failed: %v", err)
	}
	s = h.e.session()
	if s.ConvCoder != "" || !s.ForceReset {
		t.Fatalf("expected conversation reset & ForceReset=true, got conv=%q force=%v", s.ConvCoder, s.ForceReset)
	}
	doc := s.ReadDoc("COMPACT.md")
	if !strings.Contains(doc, "Previous Failed Approaches") || !strings.Contains(doc, "TestFoo failed") {
		t.Fatalf("unexpected COMPACT.md:\n%s", doc)
	}
}

func TestWatchdogIdenticalVerifyErrors(t *testing.T) {
	h := newHarness(t)
	// Always fail verification with identical error output, even after coder runs.
	h.e.vplan = verifier.Plan{
		Stacks: []string{"custom"},
		Steps:  []verifier.Step{{Name: "always-fail", Kind: "test", Cmd: "echo IDENTICAL_ERROR_XYZ >&2; exit 2"}},
	}

	_ = h.e.StartTask("watchdog verify test")
	h.waitAwait(AwaitDiscovery)
	_ = h.e.FinishDiscovery()
	h.waitAwait(AwaitApproval)
	_ = h.e.Approve()
	msgs := h.waitAwait(AwaitIdle)

	s := h.e.session()
	if s.Status != StatusPaused || !strings.Contains(s.PauseReason, "watchdog") {
		t.Fatalf("expected watchdog pause after identical verify failures, got status=%s reason=%q", s.Status, s.PauseReason)
	}
	if s.CompletedIter != 3 || s.SameErrCount != 3 {
		t.Fatalf("expected stop at iter 3 (SameErrCount=3), got iter=%d same=%d", s.CompletedIter, s.SameErrCount)
	}
	sawEscalate := false
	for _, m := range msgs {
		if i, ok := m.(InfoMsg); ok && strings.Contains(i.Text, "WATCHDOG") {
			sawEscalate = true
		}
	}
	if !sawEscalate {
		t.Fatal("expected watchdog info message")
	}
}

func TestWatchdogToolLoopDetection(t *testing.T) {
	h := newHarness(t)
	script := filepath.Join(t.TempDir(), "agy")
	body := `#!/bin/sh
echo '{"event":"init","conversation_id":"conv-loop"}'
i=1
while [ $i -le 12 ]; do
  echo '{"event":"step_update","step_update":{"step_index":'$i',"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"same.go"}}}}'
  echo '{"event":"step_update","step_update":{"step_index":'$i',"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"same.go"}}}}'
  i=$((i+1))
done
sleep 5
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	h.e.mu.Lock()
	h.e.providerBin = script
	h.e.runFunc = runner.Run
	h.e.mu.Unlock()

	_, err := h.e.runAgentOnce(t.Context(), agentRun{
		role:   "coder",
		model:  "heavy-m",
		prompt: "loop",
	})
	if !errors.Is(err, ErrToolLoop) {
		t.Fatalf("expected ErrToolLoop, got %v", err)
	}
}

func TestWatchdogAllowsDistinctEditsSameFile(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wd := &streamWatchdog{cancel: cancel}

	// 8 sequential edit_file calls on the same file with distinct targets must NOT trip the watchdog.
	for i := range 8 {
		wd.onTool(&runner.ToolCall{
			Name: "edit_file",
			Params: map[string]any{
				"Path":        "/repo/flow_phases.go",
				"Target":      fmt.Sprintf("old_block_%d", i),
				"Replacement": fmt.Sprintf("new_block_%d", i),
			},
		})
	}
	if wd.tripped() || ctx.Err() != nil {
		t.Fatalf("watchdog falsely tripped on distinct edits to the same file: sig=%q", wd.signature())
	}

	// 6 identical calls with the same params MUST still trip the watchdog.
	for range watchdogConsecLimit {
		wd.onTool(&runner.ToolCall{
			Name: "edit_file",
			Params: map[string]any{
				"Path":        "/repo/flow_phases.go",
				"Target":      "same_target",
				"Replacement": "same_replacement",
			},
		})
	}
	if !wd.tripped() || ctx.Err() == nil {
		t.Fatal("expected watchdog to trip on identical repeated tool calls")
	}
}

func TestWatchdogRedactedFileTools(t *testing.T) {
	t.Run("allows sequential redacted edit_file and interleaved read_file", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wd := &streamWatchdog{cancel: cancel}

		// Simulate reading a large file in 15 chunks interleaved with grep.
		for i := range 15 {
			tc := &runner.ToolCall{Name: "read_file", Params: map[string]any{"Path": "/repo/SDS.md"}}
			wd.onTool(tc)
			wd.onToolEnd(tc)
			if i%3 == 2 {
				g := &runner.ToolCall{Name: "run_command", Params: map[string]any{"CommandLine": fmt.Sprintf("grep -n sec_%d /repo/SDS.md", i)}}
				wd.onTool(g)
				wd.onToolEnd(g)
			}
		}
		// Simulate 12 consecutive successful edit_file calls on SDS.md where agy
		// only emits {"Path": "..."} without Target/Replacement.
		for range 12 {
			tc := &runner.ToolCall{Name: "edit_file", Params: map[string]any{"Path": "/repo/SDS.md"}}
			wd.onTool(tc)
			wd.onToolEnd(tc)
		}
		if wd.tripped() || ctx.Err() != nil {
			t.Fatalf("watchdog falsely tripped on redacted file tools: sig=%q", wd.signature())
		}
	})

	t.Run("trips quickly on repeated failed edits", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wd := &streamWatchdog{cancel: cancel}

		for range watchdogFailedConsecLimit {
			start := &runner.ToolCall{Name: "edit_file", Params: map[string]any{"Path": "/repo/SDS.md"}}
			end := &runner.ToolCall{Name: "edit_file", Params: map[string]any{"Path": "/repo/SDS.md"}, Failed: true}
			wd.onTool(start)
			wd.onToolEnd(end)
		}
		if !wd.tripped() || ctx.Err() == nil {
			t.Fatal("expected watchdog to trip on repeated failed edits")
		}
		if !strings.Contains(wd.signature(), "repeated failures") {
			t.Fatalf("expected repeated failures signature, got %q", wd.signature())
		}
	})

	t.Run("still trips on repeated identical run_command", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wd := &streamWatchdog{cancel: cancel}

		for range watchdogConsecLimit {
			tc := &runner.ToolCall{Name: "run_command", Params: map[string]any{"CommandLine": "go test ./..."}}
			wd.onTool(tc)
			wd.onToolEnd(tc)
		}
		if !wd.tripped() || ctx.Err() == nil {
			t.Fatal("expected watchdog to trip on identical run_command loop")
		}
	})

	t.Run("allows interleaved paramless exec calls across turn", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wd := &streamWatchdog{cancel: cancel}

		for i := range watchdogTotalLimit + 5 {
			for range 2 {
				ex := &runner.ToolCall{Name: "exec"}
				wd.onTool(ex)
				wd.onToolEnd(ex)
			}
			cmd := &runner.ToolCall{
				Name:   "command_execution",
				Params: map[string]any{"command": fmt.Sprintf("git show %d", i)},
			}
			wd.onTool(cmd)
			wd.onToolEnd(cmd)
		}
		if wd.tripped() || ctx.Err() != nil {
			t.Fatalf("watchdog falsely tripped on interleaved paramless exec calls: sig=%q", wd.signature())
		}

		for range watchdogConsecLimit {
			ex := &runner.ToolCall{Name: "exec"}
			wd.onTool(ex)
			wd.onToolEnd(ex)
		}
		if !wd.tripped() || ctx.Err() == nil {
			t.Fatal("expected watchdog to trip on consecutive paramless exec loop")
		}
	})
}

func TestAtomicWriteAndNonGitRewind(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state.json")
	if err := writeFileAtomic(target, []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("unexpected content: %v %q", err, string(data))
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "state.json" {
		t.Fatalf("leftover temp files found: %v", ents)
	}

	// Rewind in a non-git directory must fail gracefully with ErrNotGitRepo.
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	eng := New(t.TempDir(), LoadConfig())
	defer eng.Shutdown()
	s, err := NewSession(eng.Repo(), "non-git", 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.sess = s
	eng.mu.Unlock()
	if err := eng.Rewind(1); !errors.Is(err, ErrNotGitRepo) {
		t.Fatalf("expected ErrNotGitRepo, got %v", err)
	}
}

func TestFastFallbackEscalation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.HeavyModel = "h1"
	cfg.FastModel = "f1"
	cfg.FastChain = []string{"f1", "f2-fallback"}
	cfg.normalize()

	h := newHarness(t)
	h.e.mu.Lock()
	h.e.cfg = cfg
	h.e.vplan = verifier.Plan{Steps: []verifier.Step{{Name: "fail", Kind: "test", Cmd: "echo fail >&2; exit 1"}}}
	h.e.mu.Unlock()

	s, err := NewSession(h.e.Repo(), "fast escalation", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.LastModel = "f2-fallback" // used fallback fast model
	s.FastFails = 1
	_ = s.Save()
	h.e.mu.Lock()
	h.e.sess = s
	h.e.mu.Unlock()

	paused := h.e.handleVerifyFailure(2, cfg, verifier.Report{
		Results: []verifier.StepResult{{Step: verifier.Step{Name: "fail", Cmd: "x"}, ExitCode: 1, Output: "err"}},
	})
	if paused {
		t.Fatal("should not pause on first failure")
	}
	if got := h.e.session().FastFails; got != 2 {
		t.Fatalf("expected FastFails=2 for fallback fast model, got %d", got)
	}
	if m, _, _ := PickModel(h.e.session(), cfg.HeavyModel, cfg.FastModel); m != "h1" {
		t.Fatalf("expected escalation to heavy h1, got %q", m)
	}
}

func TestCustomCommandsLoadAndExpand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "commands")
	cmds, err := LoadCustomCommands(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 1 || cmds[0].Name != "review-diff" || cmds[0].Mode != "ask" {
		t.Fatalf("expected seeded sample command, got %+v", cmds)
	}

	custom := `---
description: Inspect package coverage
mode: direct
model: fast-override
---
Check pkg=$1 target=$2 all="$ARGUMENTS"`
	if err := os.WriteFile(filepath.Join(dir, "cov.md"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	cmds, err = LoadCustomCommands(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 2 || cmds[0].Name != "cov" || cmds[0].Model != "fast-override" {
		t.Fatalf("unexpected custom commands: %+v", cmds)
	}
	expanded := ExpandCommandTemplate(cmds[0].Template, SplitCommandArgs(`"internal/ui" 80%`))
	want := `Check pkg=internal/ui target=80% all="internal/ui 80%"`
	if expanded != want {
		t.Fatalf("expanded=%q want=%q", expanded, want)
	}
}

func TestForkTreeRenameAndExportSession(t *testing.T) {
	h := newHarness(t)
	s1, err := NewSession(h.e.Repo(), "root task", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.WriteDoc("SPEC.md", "# SPEC\nRoot"); err != nil {
		t.Fatal(err)
	}
	if err := s1.WriteDoc("PLAN.md", "# PLAN\n- [x] step 1\n- [ ] step 2"); err != nil {
		t.Fatal(err)
	}
	h.e.mu.Lock()
	h.e.sess = s1
	h.e.mu.Unlock()

	if err := h.e.RenameSession("auth-root"); err != nil {
		t.Fatal(err)
	}
	if s1.Name != "auth-root" {
		t.Fatalf("expected renamed session, got %q", s1.Name)
	}

	s2, err := h.e.ForkSession("auth-experiment")
	if err != nil {
		t.Fatal(err)
	}
	if s2.ParentID != s1.ID || s2.Name != "auth-experiment" {
		t.Fatalf("unexpected fork metadata: %+v", s2)
	}
	if !strings.Contains(s2.ReadDoc("PLAN.md"), "step 2") {
		t.Fatalf("forked session missing copied PLAN.md: %q", s2.ReadDoc("PLAN.md"))
	}

	tree := BuildSessionTree([]*Session{s2, s1})
	if len(tree) != 2 || tree[0].Session.ID != s1.ID || tree[0].Depth != 0 || tree[1].Session.ID != s2.ID || tree[1].Depth != 1 {
		t.Fatalf("unexpected session tree order/depths: %+v", tree)
	}

	expPath, err := h.e.ExportSession("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(expPath, ExportsDir()) {
		t.Fatalf("default export should stay outside target repo in %s, got %s", ExportsDir(), expPath)
	}
	raw, err := os.ReadFile(expPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "auth-experiment") || !strings.Contains(string(raw), "step 2") {
		t.Fatalf("export missing expected sections:\n%s", string(raw))
	}
}

func TestDirectAndAskModesAndBashContext(t *testing.T) {
	h := newHarness(t)
	var seenOpts []runner.Options
	var mu sync.Mutex
	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		seenOpts = append(seenOpts, opts)
		mu.Unlock()
		return h.fake.run(ctx, opts, onEvent)
	}

	h.e.AddBashContext("go test ./...", "[exit 1]\nFAIL pkg")
	if snap := h.e.Snapshot(); snap.BashCount != 1 {
		t.Fatalf("expected BashCount=1, got %d", snap.BashCount)
	}
	if err := h.e.RunDirectPrompt(ModeDirect, "fix pkg test", ""); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("DIRECT job did not finish")
	}
	if snap := h.e.Snapshot(); snap.BashCount != 0 {
		t.Fatalf("expected attached bash context consumed, got BashCount=%d", snap.BashCount)
	}

	if err := h.e.RunDirectPrompt(ModeAsk, "jelaskan arsitektur", "custom-ask-model"); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("ASK job did not finish")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenOpts) != 2 {
		t.Fatalf("expected 2 runner calls, got %d", len(seenOpts))
	}
	if !strings.Contains(seenOpts[0].Prompt, "LOCAL COMMAND OUTPUT") || !strings.Contains(seenOpts[0].Prompt, "FAIL pkg") {
		t.Fatalf("DIRECT prompt missing attached bash context:\n%s", seenOpts[0].Prompt)
	}
	if seenOpts[0].Mode != h.e.Config().CoderMode || seenOpts[0].Mode != "accept-edits" {
		t.Fatalf("DIRECT mode mismatch: got %q", seenOpts[0].Mode)
	}
	if !seenOpts[0].SkipPermissions {
		t.Fatal("expected default SkipPermissions=true on DIRECT invocation")
	}
	if seenOpts[1].Mode != h.e.Config().ReadOnlyMode || seenOpts[1].Model != "custom-ask-model" {
		t.Fatalf("ASK options mismatch: mode=%q model=%q", seenOpts[1].Mode, seenOpts[1].Model)
	}
	if !strings.Contains(seenOpts[1].Prompt, "MODE: ASK (READ-ONLY)") {
		t.Fatalf("ASK prompt missing read-only guard:\n%s", seenOpts[1].Prompt)
	}
}

func TestImmediateSteerCancelsAndRelaunches(t *testing.T) {
	h := newHarness(t)
	h.e.SetExecMode(ModeDirect)
	started := make(chan struct{}, 1)
	var promptsSeen []string
	var mu sync.Mutex

	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		n := len(promptsSeen)
		promptsSeen = append(promptsSeen, opts.Prompt)
		mu.Unlock()
		if n == 0 {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return runner.Result{}, ctx.Err()
		}
		return runner.Result{
			ConversationID: "conv-steered",
			Model:          opts.Model,
			Status:         "SUCCESS",
			Response:       "OK steered",
			GotResult:      true,
			Usage:          &runner.Usage{TotalTokens: 15, InputTokens: 9},
		}, nil
	}

	if err := h.e.RunDirectPrompt(ModeDirect, "awal", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("initial job did not start")
	}

	if err := h.e.ImmediateSteer("ganti pakai stdlib saja"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(promptsSeen) >= 2 && !h.e.Busy()
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(promptsSeen) < 2 {
		t.Fatalf("expected ImmediateSteer relaunch, got %d calls", len(promptsSeen))
	}
	if !strings.Contains(promptsSeen[1], "ganti pakai stdlib saja") {
		t.Fatalf("relaunched prompt missing steer instruction:\n%s", promptsSeen[1])
	}
}

func TestPlanProgressContextStatsAndStatusFileLifecycle(t *testing.T) {
	h := newHarness(t)
	prog := ParsePlanProgress("## Langkah Implementasi\n- [x] Setup schema\n- [x] Wire API\n- [ ] Add tests\n", 1)
	if prog.Done != 2 || prog.Total != 3 || prog.CurrentStep != "Add tests" {
		t.Fatalf("unexpected checkbox progress: %+v", prog)
	}
	numProg := ParsePlanProgress("## Langkah Implementasi\n1. Pertama\n2. Kedua\n3. Ketiga\n", 1)
	if numProg.Done != 1 || numProg.Total != 3 || numProg.CurrentStep != "Kedua" {
		t.Fatalf("unexpected numbered progress: %+v", numProg)
	}

	s, err := NewSession(h.e.Repo(), "ctx task", 5)
	if err != nil {
		t.Fatal(err)
	}
	s.LastInputTokens = 20000
	_ = s.WriteDoc("SPEC.md", strings.Repeat("a", 400))
	h.e.mu.Lock()
	h.e.sess = s
	h.e.mu.Unlock()

	stats := h.e.ContextStats()
	if stats.LastInputTokens != 20000 || stats.SpecBytes == 0 || stats.Percent <= 0 {
		t.Fatalf("unexpected ContextStats: %+v", stats)
	}

	h.e.emitStatus()
	statusPath := filepath.Join(StatusDir(), fmt.Sprintf("%d.json", os.Getpid()))
	raw, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatalf("expected runtime status file at %s: %v", statusPath, err)
	}
	var st RuntimeStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.SessionID != s.ID || st.RepoName != h.e.Repo().Name {
		t.Fatalf("unexpected RuntimeStatus JSON: %+v", st)
	}

	h.e.Shutdown()
	if _, err := os.Stat(statusPath); !os.IsNotExist(err) {
		t.Fatalf("expected runtime status file removed on Shutdown, stat err=%v", err)
	}
}

func TestGuidedGoalWithInterviewAndCustomVerify(t *testing.T) {
	h := newHarness(t)
	var seenPrompts []string
	var mu sync.Mutex
	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		seenPrompts = append(seenPrompts, opts.Prompt)
		mu.Unlock()
		return h.fake.run(ctx, opts, onEvent)
	}

	contract := GoalContract{
		Objective:       "Amankan sistem auth",
		SuccessCriteria: []string{"Unit test auth lulus", "Token expire dicek"},
		OutOfScope:      "Jangan ubah DB schema",
		VerifyCmd:       "echo custom-goal-ok",
		ScopeMode:       GoalScopeStrict,
	}
	if err := h.e.StartGuidedGoal(contract, 8, false); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitDiscovery)

	s := h.e.session()
	if s == nil || s.Goal == nil || s.MaxIter != 8 || s.Goal.ScopeMode != GoalScopeStrict {
		t.Fatalf("unexpected goal session: %+v", s)
	}
	gotGoal, goalMD := h.e.ActiveGoal()
	if gotGoal == nil || gotGoal.Objective != "Amankan sistem auth" || !strings.Contains(goalMD, "Unit test auth lulus") {
		t.Fatalf("ActiveGoal mismatch: %+v md=%q", gotGoal, goalMD)
	}
	if snap := h.e.Snapshot(); snap.GoalObjective == "" {
		t.Fatal("expected GoalObjective in Snapshot")
	}

	if err := h.e.FinishDiscovery(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitApproval)

	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)

	s = h.e.session()
	if s.Status != StatusSuccess || s.VerifyStatus != "PASS" {
		t.Fatalf("expected StatusSuccess + PASS, got status=%s verify=%s", s.Status, s.VerifyStatus)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenPrompts) < 4 {
		t.Fatalf("expected goal interview + spec + plan + code + review prompts, got %d", len(seenPrompts))
	}
	if !strings.Contains(seenPrompts[0], "ROLE: GOAL INTERVIEWER") || !strings.Contains(seenPrompts[0], "GOAL CONTRACT (GOAL.md)") {
		t.Fatalf("first turn did not use GoalInterviewer + GOAL.md:\n%s", seenPrompts[0])
	}
	var sawCoderGoal, sawReviewerGoal bool
	for _, p := range seenPrompts {
		if strings.Contains(p, "ROLE: CODER") && strings.Contains(p, "GOAL CONTRACT (GOAL.md)") {
			sawCoderGoal = true
		}
		if strings.Contains(p, "ROLE: REVIEWER") && strings.Contains(p, "GOAL CONTRACT (GOAL.md)") {
			sawReviewerGoal = true
		}
	}
	if !sawCoderGoal || !sawReviewerGoal {
		t.Fatalf("expected GOAL CONTRACT injected into coder (%v) and reviewer (%v)", sawCoderGoal, sawReviewerGoal)
	}
}

func TestGuidedGoalDirectAutoApproveAndSkipVerify(t *testing.T) {
	h := newHarness(t)
	contract := GoalContract{
		Objective:   "Tambah endpoint healthcheck",
		VerifyCmd:   "skip",
		ScopeMode:   GoalScopeOpen,
		AutoApprove: true,
	}
	if err := h.e.StartGuidedGoal(contract, 4, true); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)

	s := h.e.session()
	if s == nil {
		t.Fatal("expected session")
	}
	if s.Status != StatusSuccess || s.VerifyStatus != "SKIP" || s.Verdict != VerdictApprove {
		t.Fatalf("expected StatusSuccess + SKIP + APPROVE, got status=%s verify=%s verdict=%s",
			s.Status, s.VerifyStatus, s.Verdict)
	}
	if s.MaxIter != 4 {
		t.Fatalf("expected MaxIter=4, got %d", s.MaxIter)
	}
}

func TestCompressOutputRTKAndCavemanEffort(t *testing.T) {
	raw := "\x1b[32m=== RUN   TestA\x1b[0m\n--- PASS: TestA (0.00s)\n=== RUN   TestB\n--- PASS: TestB (0.00s)\n" +
		"warning line\nwarning line\nwarning line\n--- FAIL: TestBad (0.01s)\n    bad_test.go:12: expected 1 got 2\nFAIL\n"
	out, saved := CompressOutput("go test -v ./...", raw)
	if saved <= 0 {
		t.Fatalf("expected saved > 0, got %d", saved)
	}
	if !strings.Contains(out, "rtk-compress:") || !strings.Contains(out, "TestBad") || !strings.Contains(out, "repeated ×3") {
		t.Fatalf("unexpected compressed output:\n%s", out)
	}
	if strings.Contains(out, "--- PASS: TestA") {
		t.Fatalf("passing noise line should be collapsed:\n%s", out)
	}

	h := newHarness(t)
	if err := h.e.SetCaveman("full"); err != nil {
		t.Fatal(err)
	}
	if err := h.e.SetEffort("medium"); err != nil {
		t.Fatal(err)
	}
	var seenOpts runner.Options
	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		seenOpts = opts
		return h.fake.run(ctx, opts, onEvent)
	}
	if err := h.e.RunDirectPrompt(ModeAsk, "cek struktur", ""); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("ASK job did not finish")
	}
	if seenOpts.Effort != "medium" {
		t.Fatalf("expected Effort=medium passed to runner, got %q", seenOpts.Effort)
	}
	if !strings.Contains(seenOpts.Prompt, "OUTPUT STYLE: CAVEMAN-FULL") {
		t.Fatalf("expected Caveman prompt injected:\n%s", seenOpts.Prompt)
	}

	// Models with built-in effort suffix (-high, -medium, etc.) must omit --effort
	// so `agy` never fails with a model/effort conflict.
	if err := h.e.RunDirectPrompt(ModeAsk, "cek struktur", "gemini-4-neon-high"); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("ASK job with -high model did not finish")
	}
	if seenOpts.Effort != "" {
		t.Fatalf("expected empty Effort for model with -high suffix, got %q", seenOpts.Effort)
	}
}

func TestPerRepoRulesSmartMentionsAndSessionDelete(t *testing.T) {
	h := newHarness(t)
	repo := h.e.Repo()
	if err := AddRepoRule(repo, "Selalu pakai table-driven tests"); err != nil {
		t.Fatal(err)
	}
	conv := LoadRepoConventions(repo)
	if !strings.Contains(conv, "Selalu pakai table-driven tests") {
		t.Fatalf("expected /remember rule in LoadRepoConventions:\n%s", conv)
	}
	if err := ClearRepoRules(repo); err != nil {
		t.Fatal(err)
	}
	if LoadRepoRules(repo) != "" {
		t.Fatal("expected rules cleared")
	}

	h.e.mu.Lock()
	h.e.lastVerifyOut = "FAIL pkg/auth: invalid token"
	h.e.mu.Unlock()
	expanded := h.e.ExpandContextMentions("please check @diff and @verify")
	if !strings.Contains(expanded, "CONTEXT @diff") || !strings.Contains(expanded, "invalid token") {
		t.Fatalf("unexpected expanded mentions:\n%s", expanded)
	}

	// Verify ReloadPlanFromDisk preserves GOAL.md and DeleteSession removes session dir.
	s, err := NewSession(repo, "goal reload test", 5)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.WriteDoc("GOAL.md", "# GOAL\n- [ ] Cek A\n")
	_ = s.WriteDoc("PLAN.md", "# PLAN\n1. Do A\n")
	h.e.mu.Lock()
	h.e.sess = s
	h.e.mu.Unlock()

	if !h.e.ReloadPlanFromDisk() {
		t.Fatal("expected ReloadPlanFromDisk=true")
	}
	foundGoalDoc := false
	drainDeadline := time.After(2 * time.Second)
	for !foundGoalDoc {
		select {
		case msg := <-h.msgs:
			if dm, ok := msg.(DocsMsg); ok && strings.Contains(dm.Goal, "Cek A") {
				foundGoalDoc = true
			}
		case <-drainDeadline:
			t.Fatal("timed out waiting for DocsMsg preserving GOAL.md")
		}
	}

	sid := s.ID
	sDir := s.Dir()
	if err := h.e.DeleteSession(sid); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sDir); !os.IsNotExist(err) {
		t.Fatalf("expected session dir deleted, stat err=%v", err)
	}
}

func TestSubagentParallelAndPinnedContext(t *testing.T) {
	h := newHarness(t)
	sampleFile := filepath.Join(h.repo, "notes.txt")
	if err := os.WriteFile(sampleFile, []byte("IMPORTANT_PINNED_FACT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := h.e.PinFile("notes.txt")
	if err != nil || rel != "notes.txt" {
		t.Fatalf("PinFile failed: rel=%q err=%v", rel, err)
	}
	if st := h.e.ContextStats(); len(st.PinnedFiles) != 1 || st.PinnedBytes == 0 {
		t.Fatalf("expected pinned file in ContextStats, got %+v", st)
	}

	var promptsSeen []string
	var mu sync.Mutex
	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		promptsSeen = append(promptsSeen, opts.Prompt)
		mu.Unlock()
		return h.fake.run(ctx, opts, onEvent)
	}

	if err := h.e.RunSubagent("research", "custom-sub-model", "audit auth"); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("subagent did not finish")
	}

	if err := h.e.RunParallelSubagents([]string{"check perf", "check security"}); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("parallel subagents did not finish")
	}

	agents := h.e.AgentsSnapshot()
	if len(agents) < 3 {
		t.Fatalf("expected >=3 tracked subagent runs, got %+v", agents)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(promptsSeen) < 3 || !strings.Contains(promptsSeen[0], "IMPORTANT_PINNED_FACT") {
		t.Fatalf("expected pinned file injected into subagent prompt, saw %d calls", len(promptsSeen))
	}

	if removed := h.e.UnpinFile("notes.txt"); removed != 1 {
		t.Fatalf("expected 1 unpinned file, got %d", removed)
	}
}

func TestDetectRepoWorktree(t *testing.T) {
	mainDir := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		if out, err := gitOut(dir, args...); err != nil {
			t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(mainDir, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainDir, "init")
	runGit(mainDir, "config", "user.email", "test@orbit.dev")
	runGit(mainDir, "config", "user.name", "Test")
	runGit(mainDir, "add", ".")
	runGit(mainDir, "commit", "-m", "init")

	mainInfo := DetectRepo(mainDir)
	if !mainInfo.IsGit || mainInfo.IsWorktree {
		t.Fatalf("main repo should have IsGit=true IsWorktree=false, got %+v", mainInfo)
	}

	wtDir := filepath.Join(t.TempDir(), "wt-feature")
	runGit(mainDir, "worktree", "add", "-b", "feat/wt-test", wtDir)

	wtInfo := DetectRepo(wtDir)
	if !wtInfo.IsGit || !wtInfo.IsWorktree || wtInfo.Branch != "feat/wt-test" || wtInfo.WorktreeName != "wt-feature" {
		t.Fatalf("unexpected worktree RepoInfo: %+v", wtInfo)
	}

	// Verify ListWorktrees, AddWorktree, RemoveWorktree, and GitDirtyCounts.
	wts, err := ListWorktrees(mainDir)
	if err != nil || len(wts) != 2 {
		t.Fatalf("expected 2 worktrees, got %+v err=%v", wts, err)
	}
	extraWT := filepath.Join(t.TempDir(), "wt-extra")
	created, err := AddWorktree(mainInfo, "feat/extra", extraWT)
	if err != nil || created != extraWT {
		t.Fatalf("AddWorktree failed: created=%q err=%v", created, err)
	}
	if err := RemoveWorktree(mainInfo, extraWT); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}

	// Dirty counts: 1 staged, 1 modified, 1 untracked.
	if err := os.WriteFile(filepath.Join(mainDir, "staged.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainDir, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(mainDir, "a.txt"), []byte("modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "untracked.txt"), []byte("u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, mod, unt := GitDirtyCounts(mainDir)
	if st != 1 || mod != 1 || unt != 1 {
		t.Fatalf("expected dirty (1,1,1), got (%d,%d,%d)", st, mod, unt)
	}

	// Verify /pin persists into state.json across LoadSession.
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	eng := New(mainDir, DefaultConfig())
	defer eng.Shutdown()
	s, err := NewSession(eng.Repo(), "pin persist", 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.sess = s
	eng.mu.Unlock()
	if _, err := eng.PinFile("a.txt"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadSession(eng.Repo(), s.ID)
	if err != nil || len(reloaded.PinnedFiles) != 1 || reloaded.PinnedFiles[0] != "a.txt" {
		t.Fatalf("expected pinned file persisted in state.json, got %+v err=%v", reloaded, err)
	}
}

func TestLoadGlobalLocalRulesAndAutoDefaults(t *testing.T) {
	// DefaultConfig must auto-enable Caveman and RTK token compression.
	d := DefaultConfig()
	if d.Caveman != CavemanFull {
		t.Fatalf("expected DefaultConfig().Caveman == %q, got %q", CavemanFull, d.Caveman)
	}
	if !d.TokenCompress {
		t.Fatal("expected DefaultConfig().TokenCompress == true")
	}

	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, ".config"))
	t.Setenv("ORBIT_HOME", "")
	t.Setenv("ORBIT_CONFIG", "")
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "")

	writeRule := func(rel, content string) {
		t.Helper()
		p := filepath.Join(fakeHome, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeRule(".config/orbit/rules/global.md", "Global Orbit Rule: concise answers.")
	writeRule(".claude/CLAUDE.md", "Claude Global Rule: prefer stdlib.")
	writeRule(".gemini/GEMINI.md", "Gemini Global Rule: verify first.")
	writeRule(".cursor/rules/00-always.mdc", "---\ndescription: Always on\nalwaysApply: true\n---\n\nAlways Rule: no auto commit.")
	writeRule(".cursor/rules/99-scoped.mdc", "---\ndescription: Scoped only\nalwaysApply: false\nglobs: \"*.ts\"\n---\n\nScoped Rule: should be skipped.")
	writeRule(".cursor/rules/98-globs-only.mdc", "---\nglobs: \"*.py\"\n---\n\nGlobs-only Rule: should be skipped.")

	files := GlobalRuleFiles()
	if len(files) != 4 {
		t.Fatalf("expected 4 auto-loaded global rule files, got %d: %v", len(files), files)
	}

	loaded := LoadGlobalRules()
	for _, want := range []string{
		"Global Orbit Rule: concise answers.",
		"Claude Global Rule: prefer stdlib.",
		"Gemini Global Rule: verify first.",
		"Always Rule: no auto commit.",
	} {
		if !strings.Contains(loaded, want) {
			t.Errorf("LoadGlobalRules missing %q:\n%s", want, loaded)
		}
	}
	for _, unwanted := range []string{
		"alwaysApply: true",
		"Scoped Rule: should be skipped.",
		"Globs-only Rule: should be skipped.",
	} {
		if strings.Contains(loaded, unwanted) {
			t.Errorf("LoadGlobalRules should not contain %q:\n%s", unwanted, loaded)
		}
	}

	// Verify LoadRepoConventions automatically includes global local rules.
	repoDir := t.TempDir()
	conv := LoadRepoConventions(DetectRepo(repoDir))
	if !strings.Contains(conv, "Always Rule: no auto commit.") {
		t.Fatalf("expected LoadRepoConventions to include local global rules:\n%s", conv)
	}

	// Verify ORBIT_NO_GLOBAL_RULES=1 disables discovery cleanly.
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")
	if got := LoadGlobalRules(); got != "" {
		t.Fatalf("expected empty global rules when ORBIT_NO_GLOBAL_RULES=1, got %q", got)
	}
}

func TestFastTrackDetailedPromptLocalSpecAndVerbatimInjection(t *testing.T) {
	if IsDetailedTaskPrompt("fix login bug") {
		t.Fatal("short vague prompt must not fast-track")
	}
	detailed := `Implement copy-paste and F5 retry in orbit TUI:
1. Update internal/ui/model.go to handle mouse drag selection and F5 retry.
2. Update internal/ui/clipboard.go to strip ANSI escape codes and copy clean text.
3. Update internal/ui/view.go to show F5 retry in the footer hint.
4. Run go test -race -count=1 ./... and make install to verify everything passes.`
	if !IsDetailedTaskPrompt(detailed) {
		t.Fatal("detailed structured prompt should fast-track")
	}

	h := newHarness(t)
	var coderPrompt, reviewerPrompt string
	origRun := h.e.runFunc
	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		if strings.Contains(opts.Prompt, "ROLE: CODER") && coderPrompt == "" {
			coderPrompt = opts.Prompt
		}
		if strings.Contains(opts.Prompt, "ROLE: REVIEWER") && reviewerPrompt == "" {
			reviewerPrompt = opts.Prompt
		}
		return origRun(ctx, opts, onEvent)
	}

	if err := h.e.StartTask(detailed); err != nil {
		t.Fatal(err)
	}
	// Fast-track skips Discovery entirely and lands directly on AwaitApproval!
	h.waitAwait(AwaitApproval)
	if strings.Contains(h.calls(), "interviewer ") || strings.Contains(h.calls(), "spec ") {
		t.Fatalf("expected 0 interviewer/spec LLM calls on fast-track, got:\n%s", h.calls())
	}
	s := h.e.session()
	if !strings.HasPrefix(s.ReadDoc("SPEC.md"), "# SPEC") || !strings.Contains(s.ReadDoc("SPEC.md"), "F5 retry") {
		t.Fatalf("expected local verbatim SPEC.md, got:\n%s", s.ReadDoc("SPEC.md"))
	}

	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	if !strings.Contains(coderPrompt, "ORIGINAL USER REQUEST (VERBATIM") || !strings.Contains(coderPrompt, "internal/ui/clipboard.go") {
		t.Fatalf("expected verbatim user request injected into coder prompt:\n%s", coderPrompt)
	}
	if !strings.Contains(reviewerPrompt, "ORIGINAL USER REQUEST (VERBATIM") || !strings.Contains(reviewerPrompt, "internal/ui/clipboard.go") {
		t.Fatalf("expected verbatim user request injected into reviewer prompt:\n%s", reviewerPrompt)
	}
}

func TestContextAwareGlobalRulesFiltering(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, ".config"))
	t.Setenv("ORBIT_HOME", "")
	t.Setenv("ORBIT_CONFIG", "")
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "")

	writeRule := func(rel, content string) {
		t.Helper()
		p := filepath.Join(fakeHome, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRule(".cursor/rules/00-caveman-style.mdc", "---\nalwaysApply: true\n---\nStay terse.")
	writeRule(".cursor/rules/gitlab-mr-review.mdc", "---\nalwaysApply: true\n---\n# GitLab MR review\nUse glab.")
	writeRule(".cursor/rules/playwright-validation.mdc", "---\nalwaysApply: true\n---\n# Playwright Validation\nUse Playwright.")

	goTask := LoadGlobalRulesForTask("fix parser bug in internal/runner/parser.go")
	if !strings.Contains(goTask, "Stay terse.") {
		t.Fatalf("expected general rule kept for Go task:\n%s", goTask)
	}
	if strings.Contains(goTask, "Use glab.") || strings.Contains(goTask, "Use Playwright.") {
		t.Fatalf("expected domain-specific GitLab/Playwright rules skipped for Go CLI task:\n%s", goTask)
	}

	mrTask := LoadGlobalRulesForTask("please review gitlab mr 42")
	if !strings.Contains(mrTask, "Use glab.") {
		t.Fatalf("expected GitLab rule included for MR review task:\n%s", mrTask)
	}
	webTask := LoadGlobalRulesForTask("fix button layout on React web dashboard")
	if !strings.Contains(webTask, "Use Playwright.") {
		t.Fatalf("expected Playwright rule included for web dashboard task:\n%s", webTask)
	}
}

func TestAskAndDirectSessionPersistenceAndResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "config.toml"))
	repoDir := t.TempDir()

	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	cfg.HeavyModel = "heavy-m"
	cfg.FastModel = "fast-m"
	cfg.HeavyChain = []string{"heavy-m"}
	cfg.FastChain = []string{"fast-m"}

	// First orbit instance: run an ASK prompt and exit.
	e1 := New(repoDir, cfg)
	e1.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		return runner.Result{
			ConversationID: "conv-ask-persisted",
			Model:          opts.Model,
			Status:         "SUCCESS",
			Response:       "The reward service uses PostgreSQL.",
			GotResult:      true,
			Usage:          &runner.Usage{InputTokens: 200, OutputTokens: 50, TotalTokens: 250},
		}, nil
	}
	if err := e1.RunDirectPrompt(ModeAsk, "How does crew reward work?", ""); err != nil {
		t.Fatal(err)
	}
	if !e1.WaitIdle(5 * time.Second) {
		t.Fatal("ASK turn did not finish")
	}
	e1.Shutdown()

	// Second orbit instance (simulating exit + reopen): session must appear in /resume and restore conv_ask.
	e2 := New(repoDir, cfg)
	defer e2.Shutdown()
	sessions := e2.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("expected 1 resumable ASK session after restart, got %d", len(sessions))
	}
	if sessions[0].ExecMode != ModeAsk || sessions[0].ConvAsk != "conv-ask-persisted" {
		t.Fatalf("unexpected persisted ASK session: %+v", sessions[0])
	}

	var followUpOpts runner.Options
	e2.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		followUpOpts = opts
		return runner.Result{
			ConversationID: "conv-ask-persisted",
			Model:          opts.Model,
			Status:         "SUCCESS",
			Response:       "Yes, via the rewards table.",
			GotResult:      true,
			Usage:          &runner.Usage{InputTokens: 150, OutputTokens: 40, TotalTokens: 190},
		}, nil
	}
	if err := e2.Resume(sessions[0].ID); err != nil {
		t.Fatalf("Resume ASK session failed: %v", err)
	}
	if e2.ExecMode() != ModeAsk {
		t.Fatalf("expected ExecMode=ASK after Resume, got %s", e2.ExecMode())
	}
	if err := e2.RunDirectPrompt(ModeAsk, "Which table stores points?", ""); err != nil {
		t.Fatal(err)
	}
	if !e2.WaitIdle(5 * time.Second) {
		t.Fatal("follow-up ASK turn did not finish")
	}
	if followUpOpts.Conversation != "conv-ask-persisted" {
		t.Fatalf("expected resumed ASK turn to reuse conversation conv-ask-persisted, got %q", followUpOpts.Conversation)
	}
}

func TestResumeForceClosedEmptyDiscoveryDoesNotPanic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "config.toml"))
	repoDir := t.TempDir()

	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	cfg.HeavyModel = "heavy-m"
	cfg.FastModel = "fast-m"
	cfg.HeavyChain = []string{"heavy-m"}
	cfg.FastChain = []string{"fast-m"}

	e := New(repoDir, cfg)
	defer e.Shutdown()

	var calls int
	e.runFunc = func(_ context.Context, opts runner.Options, _ func(runner.Event)) (runner.Result, error) {
		calls++
		return runner.Result{
			ConversationID: "conv-disc-1",
			Model:          opts.Model,
			Status:         "SUCCESS",
			Response:       "STATUS: READY",
			GotResult:      true,
			Usage:          &runner.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
		}, nil
	}

	// 1. Force-closed after NewSession: Phase=DISCOVERY, Discovery=nil, Task="fix bug".
	s1, err := NewSession(e.Repo(), "fix bug", cfg.MaxIter)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Resume(s1.ID); err != nil {
		t.Fatalf("Resume s1 failed: %v", err)
	}
	if !e.WaitIdle(5 * time.Second) {
		t.Fatal("s1 discovery job did not finish")
	}
	if calls != 1 {
		t.Fatalf("expected 1 interviewer call for s1, got %d", calls)
	}
	got1 := e.session()
	if got1 == nil || len(got1.Discovery) < 2 || got1.Discovery[0].Role != "user" || got1.Discovery[0].Text != "fix bug" {
		t.Fatalf("expected s1 Discovery[0] seeded from Task, got %+v", got1)
	}

	// 2. Phase=IDLE + ExecMode=LOOP + Discovery=nil + Task="fix loop".
	s2, err := NewSession(e.Repo(), "fix loop", cfg.MaxIter)
	if err != nil {
		t.Fatal(err)
	}
	s2.Phase = PhaseIdle
	s2.ExecMode = ModeLoop
	s2.Discovery = nil
	if err := s2.Save(); err != nil {
		t.Fatal(err)
	}
	if err := e.Resume(s2.ID); err != nil {
		t.Fatalf("Resume s2 failed: %v", err)
	}
	if !e.WaitIdle(5 * time.Second) {
		t.Fatal("s2 discovery job did not finish")
	}
	if calls != 2 {
		t.Fatalf("expected 2 interviewer calls after s2, got %d", calls)
	}

	// 3. Empty Task + Discovery=nil -> AwaitDiscovery without calling interviewer.
	s3, err := NewSession(e.Repo(), "", cfg.MaxIter)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Resume(s3.ID); err != nil {
		t.Fatalf("Resume s3 failed: %v", err)
	}
	if !e.WaitIdle(5 * time.Second) {
		t.Fatal("s3 did not stay idle")
	}
	if calls != 2 {
		t.Fatalf("expected interviewer not called for empty Task, got calls=%d", calls)
	}
	if gotAwait := e.currentAwait(); gotAwait != AwaitDiscovery {
		t.Fatalf("expected AwaitDiscovery for empty Task, got %v", gotAwait)
	}
}

func TestResumeNegativeCompletedIterClamped(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORBIT_HOME", home)
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "config.toml"))
	repoDir := t.TempDir()

	cfg := DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	cfg.MaxIter = 4
	cfg.HeavyModel = "heavy-m"
	cfg.FastModel = "fast-m"
	cfg.HeavyChain = []string{"heavy-m"}
	cfg.FastChain = []string{"fast-m"}

	e := New(repoDir, cfg)
	defer e.Shutdown()
	e.runFunc = func(ctx context.Context, _ runner.Options, _ func(runner.Event)) (runner.Result, error) {
		return runner.Result{}, context.Canceled
	}

	s, err := NewSession(e.Repo(), "fix bug", 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Phase = PhaseCode
	s.CompletedIter = -2
	s.MaxIter = 0
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	if err := e.Resume(s.ID); err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	if !e.WaitIdle(5 * time.Second) {
		t.Fatal("loop job did not finish")
	}
	got := e.session()
	if got == nil {
		t.Fatal("expected active session")
	}
	if got.CompletedIter != 0 {
		t.Fatalf("expected CompletedIter clamped to 0, got %d", got.CompletedIter)
	}
	if got.MaxIter != cfg.MaxIter {
		t.Fatalf("expected MaxIter restored to %d, got %d", cfg.MaxIter, got.MaxIter)
	}
}

func TestDirectQuickAndAskGitPolicy(t *testing.T) {
	h := newHarness(t)
	var seen []string
	var mu sync.Mutex
	h.e.runFunc = func(ctx context.Context, opts runner.Options, onEvent func(runner.Event)) (runner.Result, error) {
		mu.Lock()
		seen = append(seen, opts.Prompt)
		mu.Unlock()
		return h.fake.run(ctx, opts, onEvent)
	}

	if err := h.e.RunDirectPrompt(ModeDirect, "commit perubahan", ""); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("DIRECT job did not finish")
	}
	if err := h.e.Quick("buat branch dan push"); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("Quick job did not finish")
	}
	if err := h.e.RunDirectPrompt(ModeAsk, "cek status", ""); err != nil {
		t.Fatal(err)
	}
	if !h.e.WaitIdle(5 * time.Second) {
		t.Fatal("ASK job did not finish")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("expected 3 runner calls, got %d", len(seen))
	}
	for i, name := range []string{"DIRECT", "QUICK"} {
		p := seen[i]
		if strings.Contains(p, "Do not commit.") {
			t.Fatalf("%s prompt should not contain 'Do not commit.':\n%s", name, p)
		}
		for _, want := range []string{"git commit", "git push", "git branch -d", "git push --delete", "gh repo delete"} {
			if !strings.Contains(p, want) {
				t.Fatalf("%s prompt missing %q:\n%s", name, want, p)
			}
		}
	}
	askPrompt := seen[2]
	if !strings.Contains(askPrompt, "MODE: ASK (READ-ONLY)") || !strings.Contains(askPrompt, "NEVER run git write operations") {
		t.Fatalf("ASK prompt missing read-only / git write ban:\n%s", askPrompt)
	}
}

func TestSnapshotPlanCacheInvalidation(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	dir := t.TempDir()
	cfg := DefaultConfig()
	e := New(dir, cfg)
	t.Cleanup(e.Shutdown)

	s, err := NewSession(RepoInfo{Root: dir, Cwd: dir, Name: "cache-test"}, "task", cfg.MaxIter)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteDoc("PLAN.md", "## Implementation Steps\n1. First\n2. Second\n3. Third\n"); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.sess = s
	e.mu.Unlock()

	snap := e.Snapshot()
	if snap.PlanDone != 0 || snap.PlanTotal != 3 || snap.PlanCurrent != "First" {
		t.Fatalf("initial snap = %+v", snap)
	}
	// Repeated call uses cache cleanly.
	snap2 := e.Snapshot()
	if snap2.PlanDone != 0 || snap2.PlanTotal != 3 || snap2.PlanCurrent != "First" {
		t.Fatalf("cached snap = %+v", snap2)
	}

	// Changing CompletedIter invalidates cache.
	e.mu.Lock()
	e.sess.CompletedIter = 1
	e.mu.Unlock()
	snap3 := e.Snapshot()
	if snap3.PlanDone != 1 || snap3.PlanCurrent != "Second" {
		t.Fatalf("after CompletedIter=1 snap = %+v", snap3)
	}

	// Updating PLAN.md with same-size checkbox toggle within identical mtime tick
	// must still invalidate cache via Session.WriteDoc write generation counter.
	if err := s.WriteDoc("PLAN.md", "- [ ] Done A\n- [ ] Next B\n"); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(s.dir, "PLAN.md")
	fixedTime := time.Now().Add(2 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(planPath, fixedTime, fixedTime)
	snap4a := e.Snapshot()
	if snap4a.PlanDone != 0 || snap4a.PlanTotal != 2 || snap4a.PlanCurrent != "Done A" {
		t.Fatalf("after first checkbox PLAN.md snap = %+v", snap4a)
	}
	if err := s.WriteDoc("PLAN.md", "- [x] Done A\n- [ ] Next B\n"); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(planPath, fixedTime, fixedTime) // force identical mtime and identical size
	snap4 := e.Snapshot()
	if snap4.PlanDone != 1 || snap4.PlanTotal != 2 || snap4.PlanCurrent != "Next B" {
		t.Fatalf("after same-mtime/same-size WriteDoc snap = %+v", snap4)
	}

	// External same-mtime/same-size edit + ReloadPlanFromDisk also invalidates cache.
	if err := os.WriteFile(planPath, []byte("- [x] Done A\n- [x] Next B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(planPath, fixedTime, fixedTime)
	if !e.ReloadPlanFromDisk() {
		t.Fatal("expected ReloadPlanFromDisk=true")
	}
	snap4b := e.Snapshot()
	if snap4b.PlanDone != 2 || snap4b.PlanTotal != 2 || snap4b.PlanCurrent != "" {
		t.Fatalf("after ReloadPlanFromDisk snap = %+v", snap4b)
	}

	// Removing PLAN.md invalidates cache.
	if err := os.Remove(planPath); err != nil {
		t.Fatal(err)
	}
	snap5 := e.Snapshot()
	if snap5.PlanDone != 0 || snap5.PlanTotal != 0 || snap5.PlanCurrent != "" {
		t.Fatalf("after PLAN.md remove snap = %+v", snap5)
	}
}

func TestCompressOutputAndDiffParity(t *testing.T) {
	// CompressOutput: ANSI + CRLF + passing noise + duplicate lines + failure kept.
	rawOut := "\x1b[32m=== RUN   TestA\x1b[0m\r\n--- PASS: TestA (0.00s)\r\nok  \tpkg/a\t0.01s\r\nerror line\r\nerror line\r\nFAIL: TestB\r\n"
	comp, saved := CompressOutput("go test ./...", rawOut)
	if saved <= 0 {
		t.Fatalf("expected positive savedBytes, got %d", saved)
	}
	if !strings.Contains(comp, "[rtk-compress: 3 passing/boilerplate lines collapsed]") {
		t.Fatalf("missing collapse header:\n%s", comp)
	}
	if !strings.Contains(comp, "[repeated ×2]") || !strings.Contains(comp, "FAIL: TestB") {
		t.Fatalf("unexpected compressed output:\n%s", comp)
	}

	// CompressOutput: no ANSI fast-path.
	plainOut := "duplicated long output line\r\nduplicated long output line\r\nduplicated long output line\r\nline2\r\n"
	comp2, saved2 := CompressOutput("echo hi", plainOut)
	if !strings.Contains(comp2, "duplicated long output line\n  [repeated ×3]\nline2") || saved2 <= 0 {
		t.Fatalf("plain CompressOutput = %q (saved=%d)", comp2, saved2)
	}

	// CompressDiff: lockfile + binary + source hunk.
	rawDiff := "diff --git a/go.sum b/go.sum\r\n+foo h1:abc\r\n-bar h1:def\r\n" +
		"diff --git a/img.png b/img.png\r\nBinary files a/img.png and b/img.png differ\r\n" +
		"diff --git a/main.go b/main.go\r\n@@ -1 +1 @@\r\n-old\r\n+new\r\n"
	cdiff, dsaved := CompressDiff(rawDiff)
	if dsaved <= 0 {
		t.Fatalf("expected positive diff savedBytes, got %d", dsaved)
	}
	if !strings.Contains(cdiff, "[diff-compressed: go.sum (+1/-1 lines, lockfile/generated omitted)]") {
		t.Fatalf("missing lockfile stub:\n%s", cdiff)
	}
	if !strings.Contains(cdiff, "[diff-compressed: img.png (binary file omitted)]") {
		t.Fatalf("missing binary stub:\n%s", cdiff)
	}
	if !strings.Contains(cdiff, "+new") {
		t.Fatalf("source hunk missing:\n%s", cdiff)
	}
}

func TestNeedsFreshConversationUsesCoderConvIter(t *testing.T) {
	s := &Session{ConvCoder: "c", CoderConvIter: 2}
	if NeedsFreshConversation(s, 3, 3) {
		t.Fatal("expected false at iter 3 when CoderConvIter=2, resetEvery=3")
	}
	if NeedsFreshConversation(s, 4, 3) {
		t.Fatal("expected false at iter 4 when CoderConvIter=2, resetEvery=3")
	}
	if !NeedsFreshConversation(s, 5, 3) {
		t.Fatal("expected true at iter 5 when CoderConvIter=2, resetEvery=3")
	}

	// Zero CoderConvIter preserves legacy modulo behavior.
	legacy := &Session{ConvCoder: "c"}
	if NeedsFreshConversation(legacy, 3, 3) {
		t.Fatal("legacy: expected false at iter 3")
	}
	if !NeedsFreshConversation(legacy, 4, 3) {
		t.Fatal("legacy: expected true at iter 4")
	}
}

func TestParseVerdictNegatedSeverityDoesNotDowngrade(t *testing.T) {
	v1, _ := ParseVerdict("VERDICT: APPROVE\n- none\nNo [BLOCKER] or [MAJOR] issues found.")
	if v1 != VerdictApprove {
		t.Fatalf("expected APPROVE for negated severity prose, got %q", v1)
	}
	v2, _ := ParseVerdict("VERDICT: APPROVE\n- [a.go:1] [MAJOR] nil deref")
	if v2 != VerdictRequestChanges {
		t.Fatalf("expected REQUEST_CHANGES for real [MAJOR] finding, got %q", v2)
	}
}

func TestReviewStepRetriesOnceOnUnknownVerdict(t *testing.T) {
	h := newHarness(t)
	s, err := NewSession(h.e.Repo(), "review retry test", 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteDoc("PLAN.md", "# PLAN\n- step 1"); err != nil {
		t.Fatal(err)
	}
	h.e.mu.Lock()
	h.e.sess = s
	attempts := 0
	var secondPrompt string
	h.e.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		attempts++
		if attempts == 1 {
			return runner.Result{GotResult: true, Status: "SUCCESS", Response: "Looks good overall, nice work."}, nil
		}
		secondPrompt = o.Prompt
		return runner.Result{GotResult: true, Status: "SUCCESS", Response: "VERDICT: APPROVE\n- clean"}, nil
	}
	h.e.mu.Unlock()

	verdict, _, err := h.e.reviewStep(t.Context(), 1)
	if err != nil {
		t.Fatalf("reviewStep failed: %v", err)
	}
	if verdict != VerdictApprove {
		t.Fatalf("expected VerdictApprove, got %q", verdict)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}
	if !strings.Contains(secondPrompt, "FORMAT REMINDER") {
		t.Fatal("expected format reminder in second attempt prompt")
	}
}

func TestConfigMaxSessionTokensAndEnv(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_MAX_SESSION_TOKENS", "")

	// Default is 0 (unlimited).
	cfg, err := LoadConfigWithErr(false)
	if err != nil {
		t.Fatalf("LoadConfigWithErr default: %v", err)
	}
	if cfg.MaxSessionTokens != 0 {
		t.Fatalf("expected default MaxSessionTokens=0, got %d", cfg.MaxSessionTokens)
	}

	// TOML max_session_tokens = 12345.
	if err := os.WriteFile(cfgPath, []byte("max_session_tokens = 12345\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfigWithErr(false)
	if err != nil {
		t.Fatalf("LoadConfigWithErr toml: %v", err)
	}
	if cfg.MaxSessionTokens != 12345 {
		t.Fatalf("expected MaxSessionTokens=12345, got %d", cfg.MaxSessionTokens)
	}

	// Negative TOML value normalizes to 0.
	if err := os.WriteFile(cfgPath, []byte("max_session_tokens = -50\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfigWithErr(false)
	if err != nil {
		t.Fatalf("LoadConfigWithErr negative toml: %v", err)
	}
	if cfg.MaxSessionTokens != 0 {
		t.Fatalf("expected negative MaxSessionTokens normalized to 0, got %d", cfg.MaxSessionTokens)
	}

	// Env override sets positive value, ignores negative, allows 0.
	if err := os.WriteFile(cfgPath, []byte("max_session_tokens = 999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORBIT_MAX_SESSION_TOKENS", "50000")
	cfg, err = LoadConfigWithErr(false)
	if err != nil {
		t.Fatalf("LoadConfigWithErr env: %v", err)
	}
	if cfg.MaxSessionTokens != 50000 {
		t.Fatalf("expected env MaxSessionTokens=50000, got %d", cfg.MaxSessionTokens)
	}

	t.Setenv("ORBIT_MAX_SESSION_TOKENS", "-10")
	cfg, err = LoadConfigWithErr(false)
	if err != nil {
		t.Fatalf("LoadConfigWithErr neg env: %v", err)
	}
	if cfg.MaxSessionTokens != 999 {
		t.Fatalf("expected negative env ignored (keep 999), got %d", cfg.MaxSessionTokens)
	}

	t.Setenv("ORBIT_MAX_SESSION_TOKENS", "0")
	cfg, err = LoadConfigWithErr(false)
	if err != nil {
		t.Fatalf("LoadConfigWithErr zero env: %v", err)
	}
	if cfg.MaxSessionTokens != 0 {
		t.Fatalf("expected env 0 to clear cap to 0, got %d", cfg.MaxSessionTokens)
	}
}

func TestLoopTokenBudgetPausesAndResumes(t *testing.T) {
	h := newHarness(t)
	marker := filepath.Join(t.TempDir(), "hook-fail.marker")
	h.e.mu.Lock()
	h.e.cfg.MaxSessionTokens = 25
	h.e.cfg.Hooks.OnFail = "touch " + marker
	origRun := h.e.runFunc
	h.e.runFunc = func(ctx context.Context, o runner.Options, emit func(runner.Event)) (runner.Result, error) {
		res, err := origRun(ctx, o, emit)
		if err == nil {
			res.Usage = &runner.Usage{InputTokens: 6, OutputTokens: 4, TotalTokens: 10}
		}
		return res, err
	}
	h.e.mu.Unlock()

	if err := h.e.StartTask("buat ok.flag"); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitDiscovery)
	if err := h.e.FinishDiscovery(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitApproval)
	// Discovery (10) + Planner (10) = 20 < 25, so iter 1 runs (coder+reviewer => >= 25), then pauses before iter 2.
	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	s := h.e.session()
	if s.Status != StatusPaused {
		t.Fatalf("expected StatusPaused, got %s (reason=%q)", s.Status, s.PauseReason)
	}
	if !strings.Contains(s.PauseReason, "25") || !strings.Contains(s.PauseReason, "tokens") {
		t.Fatalf("PauseReason should mention used and budget tokens: %q", s.PauseReason)
	}
	if LooksRateLimited(s.PauseReason) {
		t.Fatalf("PauseReason must not trigger LooksRateLimited: %q", s.PauseReason)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected HookOnFail marker created: %v", err)
	}

	// Clear budget and resume; loop should complete with StatusSuccess / VerdictApprove.
	if err := h.e.SetMaxSessionTokens(0); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Resume(s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	s = h.e.session()
	if s.Status != StatusSuccess || s.Verdict != VerdictApprove {
		t.Fatalf("expected StatusSuccess/VerdictApprove after resume, got status=%s verdict=%s", s.Status, s.Verdict)
	}
}

func TestLoopTokenBudgetPausedBeforeIter1ResumesIntoLoop(t *testing.T) {
	h := newHarness(t)
	h.e.mu.Lock()
	h.e.cfg.MaxSessionTokens = 15
	origRun := h.e.runFunc
	h.e.runFunc = func(ctx context.Context, o runner.Options, emit func(runner.Event)) (runner.Result, error) {
		res, err := origRun(ctx, o, emit)
		if err == nil {
			res.Usage = &runner.Usage{InputTokens: 6, OutputTokens: 4, TotalTokens: 10}
		}
		return res, err
	}
	h.e.mu.Unlock()

	if err := h.e.StartTask("buat ok.flag"); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitDiscovery)
	if err := h.e.FinishDiscovery(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitApproval)
	// Discovery (10) + Planner (10) = 20 >= 15: Approve enters loop and pauses before iter 1.
	if err := h.e.Approve(); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	s := h.e.session()
	if s.Status != StatusPaused || s.CompletedIter != 0 || s.Phase != PhaseCode {
		t.Fatalf("expected paused in PhaseCode at iter 0, got status=%s phase=%s iter=%d", s.Status, s.Phase, s.CompletedIter)
	}
	if strings.Contains(h.calls(), "coder ") {
		t.Fatalf("coder should not have been called before iter 1 pause:\n%s", h.calls())
	}

	// Raise budget and resume: must go straight into loop (not re-prompt approval).
	if err := h.e.SetMaxSessionTokens(1000); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Resume(s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitAwait(AwaitIdle)
	s = h.e.session()
	if s.Status != StatusSuccess || s.Verdict != VerdictApprove {
		t.Fatalf("expected StatusSuccess/VerdictApprove after resume, got status=%s verdict=%s", s.Status, s.Verdict)
	}
	if !strings.Contains(h.calls(), "coder ") {
		t.Fatalf("expected coder called after resume:\n%s", h.calls())
	}
}

func TestHandoffSession(t *testing.T) {
	t.Run("no_active_session", func(t *testing.T) {
		h := newHarness(t)
		if _, err := h.e.HandoffSession(""); err == nil {
			t.Fatal("expected error when no active session")
		}
		if h.e.session() != nil {
			t.Fatal("expected active session to remain nil")
		}
	})

	t.Run("busy_guard", func(t *testing.T) {
		h := newHarness(t)
		s, err := NewSession(h.e.Repo(), "busy handoff test", 3)
		if err != nil {
			t.Fatal(err)
		}
		h.e.mu.Lock()
		h.e.sess = s
		h.e.busy = true
		h.e.mu.Unlock()
		t.Cleanup(func() {
			h.e.mu.Lock()
			h.e.busy = false
			h.e.mu.Unlock()
		})

		if _, err := h.e.HandoffSession("focus"); !errors.Is(err, ErrBusy) {
			t.Fatalf("expected ErrBusy, got %v", err)
		}
		if h.e.session().ID != s.ID {
			t.Fatalf("expected active session unchanged, got %s", h.e.session().ID)
		}
	})

	t.Run("with_focus_and_parent_preserved", func(t *testing.T) {
		h := newHarness(t)
		src, err := NewSession(h.e.Repo(), "handoff root task", 5)
		if err != nil {
			t.Fatal(err)
		}
		src.Name = "root-session"
		src.ConvInterviewer = "conv-int"
		src.ConvPlanner = "conv-plan"
		src.ConvCoder = "conv-coder"
		src.ConvDirect = "conv-dir"
		src.ConvAsk = "conv-ask"
		src.DirectHistory = []Message{{Role: "user", Text: "old chat"}}
		src.LastFeedback = "verify failed on auth"
		src.PinnedFiles = []string{"auth.go"}
		src.Goal = &GoalContract{Objective: "Auth objective", SuccessCriteria: []string{"tests pass"}}
		src.RecordAttempt(IterAttempt{Iter: 1, Model: "fast-m", Outcome: "verify_fail", Summary: "TestAuth failed", ErrHash: "1234567890abcdef"})
		for name, body := range map[string]string{
			"GOAL.md": "# GOAL\nAuth objective",
			"SPEC.md": "# SPEC\nAuth spec",
			"PLAN.md": "# PLAN\n- [ ] step 1",
			"CHAT.md": "# CHAT\nold conversation log",
		} {
			if err := src.WriteDoc(name, body); err != nil {
				t.Fatal(err)
			}
		}
		if err := src.Save(); err != nil {
			t.Fatal(err)
		}

		h.e.mu.Lock()
		h.e.sess = src
		h.e.directConv = "conv-dir"
		h.e.askConv = "conv-ask"
		h.e.mu.Unlock()

		dst, err := h.e.HandoffSession("refactor auth middleware")
		if err != nil {
			t.Fatalf("HandoffSession failed: %v", err)
		}
		if dst.ID == src.ID || dst.ParentID != src.ID || !dst.ForceReset {
			t.Fatalf("unexpected child metadata: id=%s parent=%s force=%v", dst.ID, dst.ParentID, dst.ForceReset)
		}
		if dst.ConvInterviewer != "" || dst.ConvPlanner != "" || dst.ConvCoder != "" || dst.ConvDirect != "" || dst.ConvAsk != "" {
			t.Fatalf("expected all Conv* cleared on child, got %+v", dst)
		}
		if len(dst.DirectHistory) != 0 {
			t.Fatalf("expected empty DirectHistory on child, got %+v", dst.DirectHistory)
		}
		if chat := dst.ReadDoc("CHAT.md"); chat != "" {
			t.Fatalf("expected CHAT.md omitted from handoff child, got %q", chat)
		}
		for _, doc := range []string{"GOAL.md", "SPEC.md", "PLAN.md"} {
			if dst.ReadDoc(doc) == "" {
				t.Fatalf("expected %s copied to child", doc)
			}
		}
		compact := dst.ReadDoc("COMPACT.md")
		if !strings.Contains(compact, "Previous Failed Approaches") || !strings.Contains(compact, "refactor auth middleware") {
			t.Fatalf("unexpected COMPACT.md:\n%s", compact)
		}
		tl, err := os.ReadFile(filepath.Join(dst.Dir(), "logs", "timeline.log"))
		if err != nil || !strings.Contains(string(tl), "HANDOFF") {
			t.Fatalf("expected HANDOFF entry in timeline.log, err=%v content=%q", err, string(tl))
		}

		var sawDocs, sawMD bool
		deadline := time.After(2 * time.Second)
		for !(sawDocs && sawMD) {
			select {
			case msg := <-h.msgs:
				if dm, ok := msg.(DocsMsg); ok && strings.Contains(dm.Plan, "step 1") && strings.Contains(dm.Goal, "Auth objective") {
					sawDocs = true
				}
				if mm, ok := msg.(MarkdownMsg); ok && strings.Contains(mm.Body, "Session Handoff") && strings.Contains(mm.Body, "refactor auth middleware") {
					sawMD = true
				}
			case <-deadline:
				t.Fatalf("timed out waiting for DocsMsg (%v) and MarkdownMsg (%v)", sawDocs, sawMD)
			}
		}

		h.e.mu.Lock()
		dirConv, askConv := h.e.directConv, h.e.askConv
		h.e.mu.Unlock()
		if dirConv != "" || askConv != "" {
			t.Fatalf("expected engine directConv/askConv cleared, got direct=%q ask=%q", dirConv, askConv)
		}

		reloadedSrc, err := LoadSession(h.e.Repo(), src.ID)
		if err != nil {
			t.Fatal(err)
		}
		if reloadedSrc.ConvInterviewer != "conv-int" || reloadedSrc.ConvPlanner != "conv-plan" || reloadedSrc.ConvCoder != "conv-coder" || reloadedSrc.ConvDirect != "conv-dir" || reloadedSrc.ConvAsk != "conv-ask" {
			t.Fatalf("parent Conv* mutated: %+v", reloadedSrc)
		}
		if len(reloadedSrc.DirectHistory) != 1 || reloadedSrc.ReadDoc("CHAT.md") == "" {
			t.Fatalf("parent DirectHistory or CHAT.md mutated")
		}

		tree := BuildSessionTree([]*Session{dst, reloadedSrc})
		if len(tree) != 2 || tree[0].Session.ID != src.ID || tree[0].Depth != 0 || tree[1].Session.ID != dst.ID || tree[1].Depth != 1 {
			t.Fatalf("unexpected BuildSessionTree result: %+v", tree)
		}
	})

	t.Run("without_focus", func(t *testing.T) {
		h := newHarness(t)
		src, err := NewSession(h.e.Repo(), "no focus task", 3)
		if err != nil {
			t.Fatal(err)
		}
		h.e.mu.Lock()
		h.e.sess = src
		h.e.mu.Unlock()

		dst, err := h.e.HandoffSession("")
		if err != nil {
			t.Fatalf("HandoffSession failed: %v", err)
		}
		if dst.ParentID != src.ID || !dst.ForceReset {
			t.Fatalf("unexpected child metadata: parent=%s force=%v", dst.ParentID, dst.ForceReset)
		}
		if compact := dst.ReadDoc("COMPACT.md"); strings.Contains(compact, "focus:") || !strings.Contains(compact, "Session handoff from "+src.ID) {
			t.Fatalf("unexpected COMPACT.md without focus:\n%s", compact)
		}
	})
}

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

func TestEngineAutoDiscoveryAndCapabilityStripping(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "orbit-cfg", "config.toml"))
	t.Setenv("ORBIT_AGY_BIN", "")
	t.Setenv("ORBIT_CLAUDE_BIN", "")
	t.Setenv("ORBIT_CODEX_BIN", "")
	t.Setenv("ORBIT_GEMINI_BIN", "")

	binDir := t.TempDir()
	gemBin := filepath.Join(binDir, "gemini")
	if err := os.WriteFile(gemBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	repo := t.TempDir()
	cfg := DefaultConfig()
	cfg.Provider = "gemini"
	cfg.Effort = "high"

	eng := New(repo, cfg)
	defer eng.Shutdown()

	if eng.ProviderName() != "gemini" {
		t.Fatalf("ProviderName() = %q, want gemini", eng.ProviderName())
	}
	resolvedBin, err := eng.ProviderBinary()
	if err != nil || resolvedBin != gemBin {
		t.Fatalf("ProviderBinary() = (%q, %v), want (%q, nil)", resolvedBin, err, gemBin)
	}
	if eng.Config().HeavyModel != "gemini-2.5-pro" {
		t.Fatalf("expected gemini default HeavyModel, got %q", eng.Config().HeavyModel)
	}

	var gotOpts runner.Options
	eng.mu.Lock()
	eng.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		gotOpts = o
		return runner.Result{Status: "SUCCESS", Response: "ok", GotResult: true}, nil
	}
	eng.mu.Unlock()

	_, err = eng.runAgentOnce(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    eng.Config().HeavyModel,
		effort:   "high",
		mode:     "accept-edits",
		conv:     "old-conv-id",
		prompt:   "primary prompt",
		fallback: "fallback prompt",
	})
	if err != nil {
		t.Fatalf("runAgentOnce failed: %v", err)
	}
	if gotOpts.Effort != "" {
		t.Errorf("expected Effort stripped for gemini, got %q", gotOpts.Effort)
	}
	if gotOpts.Mode != "" {
		t.Errorf("expected Mode stripped for gemini, got %q", gotOpts.Mode)
	}
	if gotOpts.PrintTimeout != 0 {
		t.Errorf("expected PrintTimeout=0 for gemini, got %v", gotOpts.PrintTimeout)
	}
	if gotOpts.Provider != "gemini" {
		t.Errorf("expected Provider=gemini, got %q", gotOpts.Provider)
	}

	// Test !caps.Conversation using codex (Conversation=false) -> falls back to fallback prompt and clears conv.
	codexBin := filepath.Join(binDir, "codex")
	if err := os.WriteFile(codexBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetProvider("codex"); err != nil {
		t.Fatalf("SetProvider(codex): %v", err)
	}
	_, err = eng.runAgentOnce(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    eng.Config().HeavyModel,
		conv:     "stale-conv-id",
		prompt:   "resume prompt",
		fallback: "condensed fallback prompt",
	})
	if err != nil {
		t.Fatalf("runAgentOnce(codex) failed: %v", err)
	}
	if gotOpts.Conversation != "" {
		t.Errorf("expected Conversation cleared for codex, got %q", gotOpts.Conversation)
	}
	if gotOpts.Prompt == "resume prompt" {
		t.Errorf("expected fallback prompt when !caps.Conversation, got %q", gotOpts.Prompt)
	}
}

func TestEngineSetProviderAndSessionIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	t.Setenv("ORBIT_CONFIG", filepath.Join(home, "orbit-cfg", "config.toml"))

	binDir := t.TempDir()
	agyBin := filepath.Join(binDir, "agy")
	claudeBin := filepath.Join(binDir, "claude")
	for _, p := range []string{agyBin, claudeBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	repo := t.TempDir()
	cfg := DefaultConfig()
	cfg.Provider = "agy"
	cfg.ProviderBin = agyBin
	cfg.AgyBin = agyBin
	eng := New(repo, cfg)
	defer eng.Shutdown()

	sess, err := NewSession(DetectRepo(repo), "test cross provider", 3)
	if err != nil {
		t.Fatal(err)
	}
	sess.Provider = "agy"
	sess.ConvCoder = "agy-conv-1"
	if err := sess.Save(); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.sess = sess
	eng.mu.Unlock()

	if err := eng.SetProvider("claude"); err != nil {
		t.Fatalf("SetProvider(claude): %v", err)
	}
	if eng.ProviderName() != "claude" {
		t.Fatalf("ProviderName() = %q, want claude", eng.ProviderName())
	}
	if eng.Config().HeavyModel != "claude-opus-4-6" {
		t.Fatalf("HeavyModel = %q, want claude-opus-4-6", eng.Config().HeavyModel)
	}
	if eng.Config().AgyBin != agyBin {
		t.Fatalf("SetProvider wiped AgyBin: got %q, want %q", eng.Config().AgyBin, agyBin)
	}

	// Reload config from disk to verify persistence and AgyBin preservation.
	reloaded := LoadConfig()
	if reloaded.Provider != "claude" {
		t.Fatalf("persisted Provider = %q, want claude", reloaded.Provider)
	}
	if reloaded.AgyBin != agyBin {
		t.Fatalf("persisted AgyBin = %q, want %q", reloaded.AgyBin, agyBin)
	}
	if got := reloaded.EffectiveBinary(); got != "" {
		t.Fatalf("persisted EffectiveBinary() for claude = %q, want empty", got)
	}
	if got := reloaded.EffectiveBinaryFor("agy"); got != agyBin {
		t.Fatalf("persisted EffectiveBinaryFor(agy) = %q, want %q", got, agyBin)
	}

	var gotOpts runner.Options
	eng.mu.Lock()
	eng.runFunc = func(_ context.Context, o runner.Options, _ func(runner.Event)) (runner.Result, error) {
		gotOpts = o
		return runner.Result{Status: "SUCCESS", Response: "ok", GotResult: true}, nil
	}
	eng.mu.Unlock()

	_, err = eng.runAgentOnce(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    eng.Config().HeavyModel,
		conv:     sess.ConvCoder,
		prompt:   "resume agy",
		fallback: "fresh claude prompt",
	})
	if err != nil {
		t.Fatalf("runAgentOnce failed: %v", err)
	}
	if gotOpts.Conversation != "" {
		t.Fatalf("expected agy-conv-1 NOT passed to claude, got %q", gotOpts.Conversation)
	}
	if gotOpts.Provider != "claude" {
		t.Fatalf("expected Provider=claude, got %q", gotOpts.Provider)
	}

	// SetProvider while busy must fail with ErrBusy and leave engine state untouched.
	eng.mu.Lock()
	eng.busy = true
	eng.directConv = "claude-dir-keep"
	eng.rateLimited["claude-opus-4-6"] = true
	eng.mu.Unlock()
	if err := eng.SetProvider("agy"); !errors.Is(err, ErrBusy) {
		t.Fatalf("SetProvider while busy = %v, want ErrBusy", err)
	}
	eng.mu.Lock()
	eng.busy = false
	if eng.provider.Name() != "claude" || eng.providerBin != claudeBin || eng.directConv != "claude-dir-keep" || !eng.rateLimited["claude-opus-4-6"] {
		eng.mu.Unlock()
		t.Fatalf("SetProvider while busy mutated state: prov=%q bin=%q dir=%q rl=%v", eng.provider.Name(), eng.providerBin, eng.directConv, eng.rateLimited)
	}
	eng.mu.Unlock()

	// SetProvider must surface SaveConfig errors instead of silently ignoring them.
	blockerFile := filepath.Join(home, "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORBIT_CONFIG", filepath.Join(blockerFile, "config.toml"))
	if err := eng.SetProvider("agy"); err == nil {
		t.Fatal("expected SaveConfig error from SetProvider when ORBIT_CONFIG parent is a file")
	}
}

func TestPersistedDefaultConfigAndCLIOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	cfgPath := filepath.Join(home, "orbit-cfg", "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)
	t.Setenv("ORBIT_PROVIDER", "")
	t.Setenv("ORBIT_PROVIDER_BIN", "")
	t.Setenv("ORBIT_HEAVY", "")
	t.Setenv("ORBIT_FAST", "")
	t.Setenv("ORBIT_AGY_BIN", "")
	t.Setenv("ORBIT_CLAUDE_BIN", "")
	t.Setenv("ORBIT_GEMINI_BIN", "")

	binDir := t.TempDir()
	claudeBin := filepath.Join(binDir, "claude")
	gemBin := filepath.Join(binDir, "gemini")
	for _, p := range []string{claudeBin, gemBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	// 1. First run creates default config.toml with agy models on disk.
	first := LoadConfig()
	first.AgyBin = filepath.Join(binDir, "agy")
	if err := SaveConfig(first); err != nil {
		t.Fatal(err)
	}

	// 2. Run #2 loads persisted default config.toml and overrides --provider claude.
	// Must NOT leak AgyBin into claude and must switch default models to claude.
	second := LoadConfig()
	second.SetProviderOverride("claude")
	if got := second.EffectiveBinary(); got != "" {
		t.Fatalf("EffectiveBinary() for claude leaked AgyBin: %q", got)
	}
	if got := second.EffectiveBinaryFor("agy"); got != first.AgyBin {
		t.Fatalf("EffectiveBinaryFor(agy) = %q, want %q", got, first.AgyBin)
	}
	repo := t.TempDir()
	eng := New(repo, second)
	defer eng.Shutdown()
	if eng.ProviderName() != "claude" {
		t.Fatalf("ProviderName() = %q, want claude", eng.ProviderName())
	}
	if bin, err := eng.ProviderBinary(); err != nil || bin != claudeBin {
		t.Fatalf("ProviderBinary() = (%q, %v), want (%q, nil)", bin, err, claudeBin)
	}
	if eng.Config().HeavyModel != "claude-opus-4-6" || eng.Config().FastModel != "claude-sonnet-4-6" {
		t.Fatalf("expected claude default models on run #2, got heavy=%q fast=%q", eng.Config().HeavyModel, eng.Config().FastModel)
	}

	// 3. Passing --provider claude with --fast only must still switch heavy to claude default.
	third := LoadConfig()
	third.SetProviderOverride("claude")
	third.SetFastModel("claude-haiku-4-5")
	eng3 := New(repo, third)
	defer eng3.Shutdown()
	if eng3.Config().HeavyModel != "claude-opus-4-6" || eng3.Config().FastModel != "claude-haiku-4-5" {
		t.Fatalf("expected heavy=claude-opus-4-6 fast=claude-haiku-4-5, got heavy=%q fast=%q", eng3.Config().HeavyModel, eng3.Config().FastModel)
	}

	// 4. Overriding a custom-model claude config with --provider gemini resets to gemini defaults.
	claudeCfg := LoadConfig()
	claudeCfg.Provider = "claude"
	claudeCfg.HeavyModel = "my-custom-claude"
	claudeCfg.FastModel = "my-custom-claude-fast"
	if err := SaveConfig(claudeCfg); err != nil {
		t.Fatal(err)
	}
	fourth := LoadConfig()
	fourth.SetProviderOverride("gemini")
	eng4 := New(repo, fourth)
	defer eng4.Shutdown()
	if eng4.Config().HeavyModel != "gemini-2.5-pro" || eng4.Config().FastModel != "gemini-2.5-flash" {
		t.Fatalf("expected gemini defaults after --provider override, got heavy=%q fast=%q", eng4.Config().HeavyModel, eng4.Config().FastModel)
	}
}

func TestCrossProviderSessionConvClearingAndReload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ORBIT_HOME", filepath.Join(home, "orbit-data"))
	cfgPath := filepath.Join(home, "orbit-cfg", "config.toml")
	t.Setenv("ORBIT_CONFIG", cfgPath)

	binDir := t.TempDir()
	agyBin := filepath.Join(binDir, "agy")
	claudeBin := filepath.Join(binDir, "claude")
	for _, p := range []string{agyBin, claudeBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	repo := t.TempDir()
	cfg := DefaultConfig()
	cfg.Provider = "claude"
	eng := New(repo, cfg)
	defer eng.Shutdown()

	// ImmediateSteer error uses active provider name, not hardcoded "agy".
	if err := eng.ImmediateSteer("fix it"); err == nil || !containsAll(err.Error(), "claude") {
		t.Fatalf("ImmediateSteer err = %v, expected active provider 'claude'", err)
	}

	// Cross-provider mismatch in runAgentOnce must clear ALL s.Conv* and direct/ask convs.
	sess, err := NewSession(DetectRepo(repo), "multi-role task", 3)
	if err != nil {
		t.Fatal(err)
	}
	sess.Provider = "agy"
	sess.ConvInterviewer = "agy-int"
	sess.ConvPlanner = "agy-plan"
	sess.ConvCoder = "agy-code"
	sess.ConvDirect = "agy-dir"
	sess.ConvAsk = "agy-ask"
	if err := sess.Save(); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.sess = sess
	eng.directConv = "agy-dir"
	eng.askConv = "agy-ask"
	eng.rateLimited["gemini-4-neon-high"] = true
	eng.runFunc = func(_ context.Context, _ runner.Options, _ func(runner.Event)) (runner.Result, error) {
		return runner.Result{Status: "SUCCESS", Response: "ok", GotResult: true}, nil
	}
	eng.mu.Unlock()

	_, err = eng.runAgentOnce(context.Background(), agentRun{
		role:     prompts.Coder,
		model:    eng.Config().HeavyModel,
		conv:     sess.ConvCoder,
		prompt:   "resume",
		fallback: "fresh",
	})
	if err != nil {
		t.Fatalf("runAgentOnce failed: %v", err)
	}
	eng.mu.Lock()
	if sess.ConvInterviewer != "" || sess.ConvPlanner != "" || sess.ConvCoder != "" || sess.ConvDirect != "" || sess.ConvAsk != "" {
		eng.mu.Unlock()
		t.Fatalf("expected all session Conv* fields cleared on provider mismatch, got %+v", sess)
	}
	if eng.directConv != "" || eng.askConv != "" || len(eng.rateLimited) != 0 {
		eng.mu.Unlock()
		t.Fatalf("expected directConv/askConv/rateLimited cleared, got dir=%q ask=%q rl=%v", eng.directConv, eng.askConv, eng.rateLimited)
	}
	eng.mu.Unlock()

	// Resume on a session belonging to agy while engine is on claude must clear convs.
	sess2, err := NewSession(DetectRepo(repo), "resumed agy session", 3)
	if err != nil {
		t.Fatal(err)
	}
	sess2.Provider = "agy"
	sess2.Status = StatusActive
	sess2.Phase = PhaseIdle
	sess2.ConvDirect = "agy-dir-2"
	sess2.ConvAsk = "agy-ask-2"
	sess2.ConvCoder = "agy-coder-2"
	if err := sess2.Save(); err != nil {
		t.Fatal(err)
	}
	if err := eng.Resume(sess2.ID); err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	eng.mu.Lock()
	if eng.directConv != "" || eng.askConv != "" || eng.sess.ConvCoder != "" || eng.sess.Provider != "claude" {
		eng.mu.Unlock()
		t.Fatalf("Resume did not isolate cross-provider convs: dir=%q ask=%q sess=%+v", eng.directConv, eng.askConv, eng.sess)
	}
	eng.mu.Unlock()

	// ReloadConfigAndCommands re-resolves provider when config.toml changes provider.
	reCfg := DefaultConfig()
	reCfg.Provider = "agy"
	if err := SaveConfig(reCfg); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	eng.directConv = "claude-dir"
	eng.rateLimited["claude-opus-4-6"] = true
	eng.mu.Unlock()
	if _, err := eng.ReloadConfigAndCommands(); err != nil {
		t.Fatalf("ReloadConfigAndCommands: %v", err)
	}
	if eng.ProviderName() != "agy" {
		t.Fatalf("after reload ProviderName() = %q, want agy", eng.ProviderName())
	}
	eng.mu.Lock()
	if eng.directConv != "" || len(eng.rateLimited) != 0 {
		eng.mu.Unlock()
		t.Fatalf("expected reload provider switch to reset directConv and rateLimited")
	}
	eng.mu.Unlock()
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !filepath.IsAbs(sub) && !stringContains(s, sub) {
			return false
		}
	}
	return true
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

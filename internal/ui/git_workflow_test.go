package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fajaramaulana/orbit/internal/orchestrator"

	tea "github.com/charmbracelet/bubbletea"
)

func initUITestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Orbit UI Test")
	run("config", "user.email", "ui-test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# ui test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "chore: init")
	return dir
}

func TestReviewAndCommitSlashCommandsAndConfirmModal(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	dir := initUITestGitRepo(t)
	cfg := orchestrator.DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	eng := orchestrator.New(dir, cfg)
	m := New(eng, "0.9.8", "dark")
	m.width, m.height, m.ready = 100, 30, true

	// 1. Slash popup discovers /review and /commit
	m.ta.SetValue("/rev")
	m.updateSlashPopup()
	foundReview := false
	for _, cmd := range m.slash.matches {
		if cmd.Name == "/review" {
			foundReview = true
		}
	}
	if !foundReview {
		t.Fatalf("expected /review in slash popup matches, got %+v", m.slash.matches)
	}

	m.ta.SetValue("/com")
	m.updateSlashPopup()
	foundCommit := false
	for _, cmd := range m.slash.matches {
		if cmd.Name == "/commit" {
			foundCommit = true
		}
	}
	if !foundCommit {
		t.Fatalf("expected /commit in slash popup matches, got %+v", m.slash.matches)
	}
	m.ta.Reset()
	m.slash.active = false

	// 2. Malformed /review and /commit args report errors without starting jobs
	m.cmdReview("pr")
	m.cmdCommit("--all --agent-only")
	if len(m.blocks) < 2 {
		t.Fatalf("expected error blocks for malformed args, got %d", len(m.blocks))
	}

	// 3. Create dirty file and open commit confirmation modal
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := orchestrator.CommitPlan{
		Source:  "all",
		Files:   []string{"app.go"},
		Message: "feat: initial app",
	}
	m.Update(commitPlanReadyMsg{plan: plan})
	if m.mode != modeCommitConfirm || m.commitPlan == nil {
		t.Fatalf("expected modeCommitConfirm, got mode=%v plan=%v", m.mode, m.commitPlan)
	}
	modalView := m.renderCommitConfirmModal(80)
	if !strings.Contains(modalView, "app.go") || !strings.Contains(modalView, "feat: initial app") {
		t.Fatalf("unexpected commit confirm modal view:\n%s", modalView)
	}

	// 4. 'n' cancels without committing
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.mode != modePrompt || m.commitPlan != nil {
		t.Fatalf("expected cancel to return to modePrompt, got mode=%v", m.mode)
	}
	if changed := orchestrator.GitChangedFiles(dir); len(changed) != 1 {
		t.Fatalf("expected app.go still uncommitted after cancel, got %+v", changed)
	}

	// 5. AwaitMsg must not reset commit confirm modal; Tab/Shift+Tab must be ignored
	m.Update(commitPlanReadyMsg{plan: plan})
	m.Update(engineMsg{m: orchestrator.AwaitMsg{Mode: orchestrator.AwaitIdle}})
	if m.mode != modeCommitConfirm || m.commitPlan == nil {
		t.Fatalf("AwaitMsg clobbered modeCommitConfirm: mode=%v plan=%v", m.mode, m.commitPlan)
	}
	startTab := m.tab
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.tab != startTab || m.mode != modeCommitConfirm {
		t.Fatalf("Tab should not switch tabs in modeCommitConfirm: tab=%d mode=%v", m.tab, m.mode)
	}

	// 6. 'e' edits message, Enter saves, 'y' commits
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	if m.mode != modeCommitEdit {
		t.Fatalf("expected modeCommitEdit after 'e', got %v", m.mode)
	}
	m.Update(engineMsg{m: orchestrator.AwaitMsg{Mode: orchestrator.AwaitIdle}})
	if m.mode != modeCommitEdit {
		t.Fatalf("AwaitMsg clobbered modeCommitEdit: mode=%v", m.mode)
	}
	m.ta.SetValue("feat(ui): edited message")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.mode != modeCommitConfirm || m.commitPlan == nil || m.commitPlan.Message != "feat(ui): edited message" {
		t.Fatalf("expected updated commit message in modeCommitConfirm, got mode=%v plan=%+v", m.mode, m.commitPlan)
	}

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if cmd == nil {
		t.Fatal("expected executeCommitCmd on 'y'")
	}
	resMsg := cmd()
	m.Update(resMsg)
	if changed := orchestrator.GitChangedFiles(dir); len(changed) != 0 {
		t.Fatalf("expected clean working tree after commit, got %+v", changed)
	}
}

func TestScanSlashCommandAndPopup(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	dir := initUITestGitRepo(t)
	cfg := orchestrator.DefaultConfig()
	cfg.AgyBin = "/usr/bin/true"
	eng := orchestrator.New(dir, cfg)
	t.Cleanup(eng.Shutdown)
	m := New(eng, "0.9.8", "dark")
	m.width, m.height, m.ready = 100, 30, true

	gitStatus := func() string {
		t.Helper()
		cmd := exec.Command("git", "status", "--porcelain")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git status failed: %v\n%s", err, out)
		}
		return string(out)
	}

	// 1. Slash popup discovers /scan on /sc
	m.ta.SetValue("/sc")
	m.updateSlashPopup()
	foundScan := false
	for _, cmd := range m.slash.matches {
		if cmd.Name == "/scan" {
			foundScan = true
		}
	}
	if !foundScan {
		t.Fatalf("expected /scan in slash popup matches, got %+v", m.slash.matches)
	}
	m.ta.Reset()
	m.slash.active = false

	// 2. /scan on clean repo renders clean status
	m.runCommand("/scan")
	last := m.blocks[len(m.blocks)-1].text
	if !strings.Contains(last, "Secret scan clean") {
		t.Fatalf("expected clean scan message, got %q", last)
	}

	// 3. Add secret file: /scan reports finding without raw secret; /scan staged is clean
	ghKey := "ghp_1234567890abcdefghijklmnopqrstuv"
	if err := os.WriteFile(filepath.Join(dir, "leak.go"), []byte("package main\nvar s = \""+ghKey+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeStatus := gitStatus()

	m.runCommand("/scan")
	last = m.blocks[len(m.blocks)-1].text
	if !strings.Contains(last, "leak.go:2") || !strings.Contains(last, "github_token") || strings.Contains(last, ghKey) {
		t.Fatalf("unexpected /scan output: %q", last)
	}

	m.runCommand("/scan staged")
	last = m.blocks[len(m.blocks)-1].text
	if !strings.Contains(last, "Secret scan clean (staged diff)") {
		t.Fatalf("expected clean staged scan, got %q", last)
	}
	if afterStatus := gitStatus(); afterStatus != beforeStatus {
		t.Fatalf("/scan mutated git repo:\nbefore:\n%s\nafter:\n%s", beforeStatus, afterStatus)
	}

	// 4. Stage secret file: /scan staged reports finding without raw secret
	cmd := exec.Command("git", "add", "leak.go")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v\n%s", err, out)
	}
	beforeStatus = gitStatus()

	m.runCommand("/scan staged")
	last = m.blocks[len(m.blocks)-1].text
	if !strings.Contains(last, "leak.go:2") || !strings.Contains(last, "github_token") || strings.Contains(last, ghKey) {
		t.Fatalf("unexpected /scan staged output: %q", last)
	}

	// 5. Malformed arg renders usage warning
	m.runCommand("/scan badarg")
	last = m.blocks[len(m.blocks)-1].text
	if !strings.Contains(last, "Usage: /scan [staged]") {
		t.Fatalf("expected usage warning for /scan badarg, got %q", last)
	}

	if afterStatus := gitStatus(); afterStatus != beforeStatus {
		t.Fatalf("/scan mutated git repo:\nbefore:\n%s\nafter:\n%s", beforeStatus, afterStatus)
	}
}

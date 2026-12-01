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

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@orbit.local")
	run("config", "user.name", "Orbit Test")
	if err := os.WriteFile(filepath.Join(d, "one.txt"), []byte("one-orig\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "two.txt"), []byte("two-orig\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
	return d
}

func TestRevertAutocompleteAndDiffTabSelectiveRevert(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	repo := initTestGitRepo(t)
	_ = os.WriteFile(filepath.Join(repo, "one.txt"), []byte("one-edited\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "two.txt"), []byte("two-edited\n"), 0o644)

	eng := orchestrator.New(repo, orchestrator.DefaultConfig())
	t.Cleanup(eng.Shutdown)
	m := New(eng, "0.6.0", "dark")
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// 1. Test /revert autocomplete popup for changed files.
	m.ta.SetValue("/revert on")
	m.ta.CursorEnd()
	m.updateRevertPopup()
	if !m.revertPop.active || len(m.revertPop.matches) == 0 || m.revertPop.matches[0].Path != "one.txt" {
		t.Fatalf("expected revert popup matching one.txt, got active=%v matches=%+v", m.revertPop.active, m.revertPop.matches)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.ta.Value() != "/revert one.txt" {
		t.Fatalf("expected Tab to complete '/revert one.txt', got %q", m.ta.Value())
	}
	m.ta.Reset()

	// 2. Switch to Diff tab, load changed files, navigate to two.txt, press 'r' then 'y'.
	m.tab = tabDiff
	_, _ = m.Update(diffMsg{
		diff:  orchestrator.GitDiff(repo),
		stat:  orchestrator.GitDiffStat(repo),
		files: eng.ChangedFiles(),
	})
	if len(m.diffFiles) != 2 || m.diffCursor != 0 {
		t.Fatalf("expected 2 diffFiles cursor=0, got len=%d cursor=%d", len(m.diffFiles), m.diffCursor)
	}
	// Move down to two.txt.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	if m.diffCursor != 1 || m.diffFiles[m.diffCursor].Path != "two.txt" {
		t.Fatalf("expected cursor on two.txt, got %d (%+v)", m.diffCursor, m.diffFiles)
	}
	// Press 'r' -> confirmation bar active; press 'n' -> cancelled without reverting.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if m.diffConfirmRevert != "two.txt" {
		t.Fatalf("expected diffConfirmRevert='two.txt', got %q", m.diffConfirmRevert)
	}
	if !strings.Contains(m.View(), "Confirm Revert") {
		t.Fatalf("expected confirmation bar in View()")
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.diffConfirmRevert != "" {
		t.Fatalf("expected cancel to clear diffConfirmRevert")
	}

	// Press 'x' then 'y' -> reverts two.txt, keeping one.txt edited!
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	gotOne, _ := os.ReadFile(filepath.Join(repo, "one.txt"))
	gotTwo, _ := os.ReadFile(filepath.Join(repo, "two.txt"))
	if string(gotOne) != "one-edited\n" {
		t.Fatalf("expected one.txt untouched, got %q", string(gotOne))
	}
	if string(gotTwo) != "two-orig\n" {
		t.Fatalf("expected two.txt reverted to HEAD, got %q", string(gotTwo))
	}
}

func TestStatsSlashCommand(t *testing.T) {
	t.Setenv("ORBIT_HOME", t.TempDir())
	t.Setenv("ORBIT_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("ORBIT_NO_GLOBAL_RULES", "1")

	eng := orchestrator.New(t.TempDir(), orchestrator.DefaultConfig())
	t.Cleanup(eng.Shutdown)
	m := New(eng, "0.6.0", "dark")
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	m.runCommand("/stats")
	var joined strings.Builder
	for _, b := range m.blocks {
		joined.WriteString(b.text)
	}
	if !strings.Contains(joined.String(), "Token & Cost Telemetry") {
		t.Fatalf("expected /stats telemetry block, got:\n%s", joined.String())
	}
}

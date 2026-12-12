package verifier

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectMonorepoChangedFilesOnlyRunsAffectedModules(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")

	root := t.TempDir()
	// Create 4 modules: Go, Node, PHP, Python
	touch(t, root, "services/api/go.mod", "module example.com/api\n")
	touch(t, root, "apps/web/package.json", `{"scripts":{"lint":"eslint .","test":"vitest run"}}`)
	touch(t, root, "services/billing/composer.json", `{}`)
	touch(t, root, "services/billing/vendor/bin/phpunit", "")
	touch(t, root, "ml/worker/pyproject.toml", "[project]\nname='worker'\n")
	touch(t, root, "ml/worker/.venv/bin/pytest", "")

	mods := DetectModules(root)
	if len(mods) != 4 {
		t.Fatalf("expected 4 modules, got %+v", mods)
	}

	// Only services/api changed -> only Go steps for services/api should run.
	p1 := DetectMonorepo(root, "", []string{"services/api/handler.go"})
	if len(p1.Steps) != 3 {
		t.Fatalf("expected 3 Go steps for services/api, got %+v", p1.Steps)
	}
	wantDir := filepath.Join(root, "services", "api")
	for _, st := range p1.Steps {
		if !strings.HasPrefix(st.Name, "[services/api] ") {
			t.Fatalf("expected step name prefixed with [services/api], got %q", st.Name)
		}
		if st.Dir != wantDir {
			t.Fatalf("expected step Dir=%q, got %q", wantDir, st.Dir)
		}
	}

	// Two modules changed -> steps for both apps/web and ml/worker.
	p2 := DetectMonorepo(root, "", []string{"apps/web/src/App.tsx", "ml/worker/train.py"})
	joined := names(p2)
	if !strings.Contains(joined, "[apps/web] lint") || !strings.Contains(joined, "[ml/worker] pytest") {
		t.Fatalf("expected steps for apps/web and ml/worker, got %q", joined)
	}
	if strings.Contains(joined, "[services/api]") || strings.Contains(joined, "[services/billing]") {
		t.Fatalf("unexpected unaffected module in steps: %q", joined)
	}
}

func TestDetectMonorepoRootConfigFallback(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")

	root := t.TempDir()
	touch(t, root, "Makefile", "lint:\n\techo root-lint\ntest:\n\techo root-test\n")
	touch(t, root, "services/api/go.mod", "module example.com/api\n")
	touch(t, root, "apps/web/package.json", `{"scripts":{"test":"vitest run"}}`)

	// Root config changed (Makefile) -> fall back to root verifier!
	pRoot := DetectMonorepo(root, "", []string{"Makefile", "services/api/main.go"})
	if names(pRoot) != "make lint,make test" {
		t.Fatalf("expected fallback to root Makefile verifier, got %q", names(pRoot))
	}

	// Explicit override always takes precedence.
	pOverride := DetectMonorepo(root, "echo custom-check", []string{"services/api/main.go"})
	if names(pOverride) != "echo custom-check" {
		t.Fatalf("expected explicit override to win, got %q", names(pOverride))
	}
}

func TestRunRespectsStepDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "services", "api")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	touch(t, sub, "marker.txt", "inside-sub")

	plan := Plan{Steps: []Step{
		{Name: "[services/api] check-cwd", Kind: "test", Cmd: "cat marker.txt", Dir: sub},
	}}
	rep := Run(t.Context(), root, plan, Hooks{}, nil)
	if !rep.Passed() {
		t.Fatalf("expected step running in sub-module Dir to pass, got %+v", rep.Results)
	}
	if !strings.Contains(rep.Results[0].Output, "inside-sub") {
		t.Fatalf("expected output from sub-module marker.txt, got %q", rep.Results[0].Output)
	}
}

func TestDetectMonorepoRustSubmoduleAndRootLock(t *testing.T) {
	noTools(t)
	root := t.TempDir()
	touch(t, root, "Cargo.toml", "[workspace]\nmembers = [\"crates/core\"]\n")
	touch(t, root, "Cargo.lock", "# lock\n")
	touch(t, root, "crates/core/Cargo.toml", "[package]\nname = \"core\"\n")
	touch(t, root, "crates/core/src/lib.rs", "pub fn ok() {}\n")

	mods := DetectModules(root)
	foundCore := false
	for _, m := range mods {
		if m.RelDir == "crates/core" {
			foundCore = true
		}
	}
	if !foundCore {
		t.Fatalf("expected crates/core Rust module discovered, got %+v", mods)
	}
	if !IsRootConfigFile("Cargo.lock") {
		t.Fatal("expected IsRootConfigFile(Cargo.lock) == true")
	}

	// Touching root Cargo.lock should fall back to root plan (all modules / root), not empty.
	// Use a Go module in root or cargo stub so steps are non-empty when LookPath fails.
	touch(t, root, "Makefile", "test:\n\techo ok\n")
	pLock := DetectMonorepo(root, "", []string{"Cargo.lock"})
	if len(pLock.Steps) == 0 {
		t.Fatalf("expected non-empty plan when Cargo.lock changed")
	}
}

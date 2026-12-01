package verifier

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func touch(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func noTools(t *testing.T) {
	old := LookPath
	LookPath = func(string) (string, error) { return "", errors.New("nope") }
	t.Cleanup(func() { LookPath = old })
}

func names(p Plan) string {
	var n []string
	for _, s := range p.Steps {
		n = append(n, s.Name)
	}
	return strings.Join(n, ",")
}

func TestDetectGo(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")
	d := t.TempDir()
	touch(t, d, "go.mod", "module x\n")
	p := Detect(d)
	if p.StackLabel() != "Go" || names(p) != "gofmt,go vet,go test" {
		t.Fatalf("got %s / %s", p.StackLabel(), names(p))
	}
}

func TestDetectGoWithMakefile(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")
	d := t.TempDir()
	touch(t, d, "go.mod", "module x\n")
	touch(t, d, "Makefile", "VAR := 1\nbuild:\n\tgo build\ntest: build\n\tgo test ./...\n")
	p := Detect(d)
	if names(p) != "gofmt,go vet,make test" {
		t.Fatalf("got %s", names(p))
	}
}

func TestDetectLaravel(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")
	d := t.TempDir()
	touch(t, d, "artisan", "")
	touch(t, d, "composer.json", "{}")
	touch(t, d, "vendor/bin/pint", "")
	p := Detect(d)
	if p.StackLabel() != "Laravel" || names(p) != "pint,artisan test" {
		t.Fatalf("got %s / %s", p.StackLabel(), names(p))
	}
}

func TestDetectNode(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")
	d := t.TempDir()
	touch(t, d, "package.json", `{"scripts":{"lint":"eslint .","test":"vitest run","typecheck":"tsc"},"dependencies":{"next":"14"},"devDependencies":{"typescript":"5"}}`)
	touch(t, d, "pnpm-lock.yaml", "")
	p := Detect(d)
	if p.StackLabel() != "Next.js/TS" || names(p) != "lint,typecheck,test" {
		t.Fatalf("got %s / %s", p.StackLabel(), names(p))
	}
	if p.Steps[2].Cmd != "CI=true pnpm run test" {
		t.Fatalf("cmd %q", p.Steps[2].Cmd)
	}
}

func TestDetectNodeDefaultTestScriptSkipped(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")
	d := t.TempDir()
	touch(t, d, "package.json", `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`)
	if p := Detect(d); len(p.Steps) != 0 {
		t.Fatalf("got %s", names(p))
	}
}

func TestDetectPythonVenv(t *testing.T) {
	noTools(t)
	t.Setenv("ORBIT_VERIFY", "")
	d := t.TempDir()
	touch(t, d, "pyproject.toml", "[project]\nname='x'\n")
	touch(t, d, ".venv/bin/ruff", "")
	touch(t, d, ".venv/bin/pytest", "")
	p := Detect(d)
	if names(p) != "ruff format,ruff,pytest" {
		t.Fatalf("got %s", names(p))
	}
}

func TestDetectOverride(t *testing.T) {
	t.Setenv("ORBIT_VERIFY", "make lint ;; make test")
	p := Detect(t.TempDir())
	if len(p.Steps) != 2 || p.Steps[1].Cmd != "make test" {
		t.Fatalf("got %+v", p.Steps)
	}
}

func TestRunPassFail(t *testing.T) {
	d := t.TempDir()
	plan := Plan{Steps: []Step{
		{Name: "ok", Kind: "lint", Cmd: "echo hello"},
		{Name: "bad", Kind: "test", Cmd: "echo boom >&2; exit 2"},
	}}
	var lines []string
	rep := Run(t.Context(), d, plan, Hooks{OnLine: func(_ Step, l string) { lines = append(lines, l) }}, nil)
	if rep.Passed() {
		t.Fatal("should fail")
	}
	if rep.Results[1].ExitCode != 2 || !strings.Contains(rep.FailureLog(0), "boom") {
		t.Fatalf("bad report: %+v", rep.Results[1])
	}
	if !rep.FailedKinds()["test"] || rep.FailedKinds()["lint"] {
		t.Fatal("failed kinds wrong")
	}
	if strings.Join(lines, "|") != "hello|boom" {
		t.Fatalf("lines %v", lines)
	}
	if !Run(t.Context(), d, Plan{}, Hooks{}, nil).Passed() {
		t.Fatal("empty plan should pass")
	}
}

func TestRunGofmtCheck(t *testing.T) {
	if _, err := LookPath("gofmt"); err != nil {
		t.Skip("gofmt not available")
	}
	d := t.TempDir()
	touch(t, d, "a.go", "package a\nfunc  X( ) {}\n")
	touch(t, d, "my file.go", "package a\nfunc  Y( ) {}\n")
	rep := Run(t.Context(), d, Plan{Steps: []Step{{Name: "gofmt", Cmd: gofmtCheck}}}, Hooks{}, nil)
	if rep.Passed() || !strings.Contains(rep.Results[0].Output, "a.go") || !strings.Contains(rep.Results[0].Output, "my file.go") {
		t.Fatalf("expected gofmt failure for both files, got %+v", rep.Results[0])
	}
	touch(t, d, "a.go", "package a\n\nfunc X() {}\n")
	touch(t, d, "my file.go", "package a\n\nfunc Y() {}\n")
	rep = Run(t.Context(), d, Plan{Steps: []Step{{Name: "gofmt", Cmd: gofmtCheck}}}, Hooks{}, nil)
	if !rep.Passed() {
		t.Fatalf("expected pass, got %+v", rep.Results[0])
	}
}

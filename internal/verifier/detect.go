// Package verifier auto-detects the project stack in the current working
// directory and runs its formatter / linter / test commands locally
// (zero AI quota). Nothing is ever written into the repository.
package verifier

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Step is one verification command.
type Step struct {
	Name string // e.g. "gofmt", "go vet", "go test"
	Kind string // format | lint | test
	Cmd  string // executed with `sh -c`
	Dir  string // optional working directory override (used for monorepo sub-modules)
}

// Plan is the detected verification pipeline.
type Plan struct {
	Stacks []string
	Steps  []Step
}

// StackLabel returns a short human label, e.g. "Go" or "Laravel+Node".
func (p Plan) StackLabel() string {
	if len(p.Stacks) == 0 {
		return "unknown"
	}
	return strings.Join(p.Stacks, "+")
}

// Commands lists the shell commands, one per line.
func (p Plan) Commands() string {
	var b strings.Builder
	for _, s := range p.Steps {
		b.WriteString("- ")
		b.WriteString(s.Cmd)
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// gofmtCheck lists unformatted Go files (tracked + new untracked, excluding
// vendor/ and testdata/) using null-delimited paths so spaces and special
// characters are handled safely. Read-only.
const gofmtCheck = `out=$( { if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then git ls-files -z -co --exclude-standard -- '*.go' 2>/dev/null; else find . -name '*.go' -not -path './.git/*' -print0; fi; } | grep -z -v -e '^vendor/' -e '^\./vendor/' -e '/testdata/' -e '^testdata/' | xargs -0 -r sh -c 'for f do [ -f "$f" ] && gofmt -l "$f"; done' _ 2>&1 ); if [ -n "$out" ]; then echo "Unformatted Go files:"; echo "$out"; exit 1; fi; echo "gofmt OK"`

// LookPath is overridable in tests.
var LookPath = exec.LookPath

func has(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func hasTool(name string) bool {
	_, err := LookPath(name)
	return err == nil
}

// Detect inspects dir and builds a verification plan. ORBIT_VERIFY, when
// set, overrides detection entirely (commands separated by ";;" or newlines).
func Detect(dir string) Plan {
	return DetectWithOverride(dir, "")
}

// DetectWithOverride behaves like Detect, except overrideCmd (e.g. from
// config.toml [repos."..."] verify_cmd) overrides auto-detection when
// ORBIT_VERIFY is not set.
func DetectWithOverride(dir, overrideCmd string) Plan {
	var p Plan
	ov := strings.TrimSpace(os.Getenv("ORBIT_VERIFY"))
	if ov == "" {
		ov = strings.TrimSpace(overrideCmd)
	}
	if ov != "" {
		p.Stacks = []string{"custom"}
		for _, c := range splitOverride(ov) {
			p.Steps = append(p.Steps, Step{Name: c, Kind: "custom", Cmd: c})
		}
		p.Stacks = append(p.Stacks, detectStacksOnly(dir)...)
		return p
	}

	mk := makeTargets(dir)
	var langSteps []Step

	// ---- Go
	if has(dir, "go.mod") {
		p.Stacks = append(p.Stacks, "Go")
		langSteps = append(langSteps,
			Step{Name: "gofmt", Kind: "format", Cmd: gofmtCheck},
			Step{Name: "go vet", Kind: "lint", Cmd: "go vet ./..."},
		)
		if hasTool("golangci-lint") {
			langSteps = append(langSteps, Step{Name: "golangci-lint", Kind: "lint", Cmd: "golangci-lint run ./..."})
		}
		langSteps = append(langSteps, Step{Name: "go test", Kind: "test", Cmd: "go test ./..."})
	}

	// ---- Rust
	if has(dir, "Cargo.toml") {
		p.Stacks = append(p.Stacks, "Rust")
		langSteps = append(langSteps, Step{Name: "cargo fmt", Kind: "format", Cmd: "cargo fmt --all -- --check"})
		langSteps = append(langSteps, Step{Name: "cargo clippy", Kind: "lint", Cmd: "cargo clippy --all-targets -- -D warnings"})
		langSteps = append(langSteps, Step{Name: "cargo test", Kind: "test", Cmd: "cargo test"})
	}

	// ---- PHP / Laravel
	if has(dir, "artisan") || has(dir, "composer.json") {
		if has(dir, "artisan") {
			p.Stacks = append(p.Stacks, "Laravel")
		} else {
			p.Stacks = append(p.Stacks, "PHP")
		}
		if has(dir, "vendor/bin/pint") {
			langSteps = append(langSteps, Step{Name: "pint", Kind: "format", Cmd: "vendor/bin/pint --test"})
		} else if has(dir, "vendor/bin/php-cs-fixer") {
			langSteps = append(langSteps, Step{Name: "php-cs-fixer", Kind: "format", Cmd: "vendor/bin/php-cs-fixer fix --dry-run --diff"})
		}
		if has(dir, "vendor/bin/phpstan") {
			langSteps = append(langSteps, Step{Name: "phpstan", Kind: "lint", Cmd: "vendor/bin/phpstan analyse --no-progress"})
		}
		switch {
		case has(dir, "artisan"):
			langSteps = append(langSteps, Step{Name: "artisan test", Kind: "test", Cmd: "php artisan test"})
		case has(dir, "vendor/bin/pest"):
			langSteps = append(langSteps, Step{Name: "pest", Kind: "test", Cmd: "vendor/bin/pest"})
		case has(dir, "vendor/bin/phpunit"):
			langSteps = append(langSteps, Step{Name: "phpunit", Kind: "test", Cmd: "vendor/bin/phpunit"})
		}
	}

	// ---- Node
	if has(dir, "package.json") {
		label, steps := nodeSteps(dir)
		p.Stacks = append(p.Stacks, label)
		langSteps = append(langSteps, steps...)
	}

	// ---- Python
	if has(dir, "pyproject.toml") || has(dir, "requirements.txt") || has(dir, "setup.py") || has(dir, "setup.cfg") {
		p.Stacks = append(p.Stacks, "Python")
		langSteps = append(langSteps, pythonSteps(dir)...)
	}

	// ---- Makefile: prefer the project's canonical targets.
	if len(mk) > 0 {
		if len(p.Stacks) == 0 {
			p.Stacks = append(p.Stacks, "Make")
		}
		if mk["lint"] {
			langSteps = replaceKind(langSteps, "lint", Step{Name: "make lint", Kind: "lint", Cmd: "make lint"})
		}
		if mk["test"] {
			langSteps = replaceKind(langSteps, "test", Step{Name: "make test", Kind: "test", Cmd: "make test"})
		} else if mk["check"] && len(langSteps) == 0 {
			langSteps = append(langSteps, Step{Name: "make check", Kind: "test", Cmd: "make check"})
		}
	}

	p.Steps = langSteps
	return p
}

func detectStacksOnly(dir string) []string {
	var s []string
	for f, label := range map[string]string{"go.mod": "Go", "artisan": "Laravel", "package.json": "Node", "pyproject.toml": "Python", "Cargo.toml": "Rust"} {
		if has(dir, f) {
			s = append(s, label)
		}
	}
	sort.Strings(s)
	return s
}

var overrideSplitRe = regexp.MustCompile(`;;|\n`)

func splitOverride(s string) []string {
	var out []string
	for _, part := range overrideSplitRe.Split(s, -1) {
		if c := strings.TrimSpace(part); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func replaceKind(steps []Step, kind string, repl Step) []Step {
	var out []Step
	replaced := false
	for _, s := range steps {
		if s.Kind == kind {
			if !replaced {
				out = append(out, repl)
				replaced = true
			}
			continue
		}
		out = append(out, s)
	}
	if !replaced {
		out = append(out, repl)
	}
	return out
}

var makeTargetRe = regexp.MustCompile(`(?m)^([A-Za-z0-9_.-]+)\s*:([^=]|$)`)

func makeTargets(dir string) map[string]bool {
	var b []byte
	for _, n := range []string{"Makefile", "makefile", "GNUmakefile"} {
		if data, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
			b = data
			break
		}
	}
	if b == nil {
		return nil
	}
	t := map[string]bool{}
	for _, m := range makeTargetRe.FindAllStringSubmatch(string(b), -1) {
		t[m[1]] = true
	}
	return t
}

type packageJSON struct {
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func nodeSteps(dir string) (string, []Step) {
	var pj packageJSON
	if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		_ = json.Unmarshal(b, &pj)
	}
	pm := "npm"
	switch {
	case has(dir, "pnpm-lock.yaml"):
		pm = "pnpm"
	case has(dir, "yarn.lock"):
		pm = "yarn"
	case has(dir, "bun.lockb") || has(dir, "bun.lock"):
		pm = "bun"
	}
	dep := func(n string) bool { _, a := pj.Dependencies[n]; _, b := pj.DevDependencies[n]; return a || b }
	label := "Node"
	switch {
	case dep("next"):
		label = "Next.js"
	case dep("@nestjs/core"):
		label = "NestJS"
	case dep("nuxt"):
		label = "Nuxt"
	case dep("vue"):
		label = "Vue"
	case dep("svelte"):
		label = "Svelte"
	case dep("react"):
		label = "React"
	}
	if dep("typescript") {
		label += "/TS"
	}
	run := func(s string) string {
		if pm == "npm" {
			return "npm run --silent " + s
		}
		return pm + " run " + s
	}
	var steps []Step
	for _, s := range []string{"format:check", "fmt:check", "prettier:check"} {
		if _, ok := pj.Scripts[s]; ok {
			steps = append(steps, Step{Name: s, Kind: "format", Cmd: run(s)})
			break
		}
	}
	if _, ok := pj.Scripts["lint"]; ok {
		steps = append(steps, Step{Name: "lint", Kind: "lint", Cmd: run("lint")})
	}
	for _, s := range []string{"typecheck", "type-check", "tsc"} {
		if _, ok := pj.Scripts[s]; ok {
			steps = append(steps, Step{Name: s, Kind: "lint", Cmd: run(s)})
			break
		}
	}
	if t, ok := pj.Scripts["test"]; ok && !strings.Contains(t, "no test specified") {
		steps = append(steps, Step{Name: "test", Kind: "test", Cmd: "CI=true " + run("test")})
	}
	return label, steps
}

func pythonSteps(dir string) []Step {
	bin := func(name string) (string, bool) {
		for _, venv := range []string{".venv", "venv", "env"} {
			p := filepath.Join(venv, "bin", name)
			if has(dir, p) {
				return p, true
			}
		}
		if hasTool(name) {
			return name, true
		}
		return "", false
	}
	var steps []Step
	if r, ok := bin("ruff"); ok {
		steps = append(steps, Step{Name: "ruff format", Kind: "format", Cmd: r + " format --check ."})
		steps = append(steps, Step{Name: "ruff", Kind: "lint", Cmd: r + " check ."})
	} else if b, ok := bin("black"); ok {
		steps = append(steps, Step{Name: "black", Kind: "format", Cmd: b + " --check ."})
		if f, ok := bin("flake8"); ok {
			steps = append(steps, Step{Name: "flake8", Kind: "lint", Cmd: f})
		}
	} else if f, ok := bin("flake8"); ok {
		steps = append(steps, Step{Name: "flake8", Kind: "lint", Cmd: f})
	}
	if m, ok := bin("mypy"); ok && (has(dir, "mypy.ini") || fileContains(filepath.Join(dir, "pyproject.toml"), "[tool.mypy]")) {
		steps = append(steps, Step{Name: "mypy", Kind: "lint", Cmd: m + " ."})
	}
	if pt, ok := bin("pytest"); ok {
		steps = append(steps, Step{Name: "pytest", Kind: "test", Cmd: pt + " -q"})
	} else if py, ok := bin("python3"); ok {
		steps = append(steps, Step{Name: "unittest", Kind: "test", Cmd: py + " -m unittest discover -q"})
	}
	return steps
}

func fileContains(path, needle string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), needle)
}

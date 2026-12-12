package verifier

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Module describes a detected project module (root or sub-module) inside a
// repository.
type Module struct {
	RelDir    string // "." for root, or slash-separated relative path (e.g. "services/api")
	Manifests []string
}

var moduleManifests = []string{
	"go.mod",
	"package.json",
	"composer.json",
	"pyproject.toml",
	"Cargo.toml",
}

var monorepoSkipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	".venv":        true,
	"venv":         true,
	"env":          true,
	"dist":         true,
	"build":        true,
	"target":       true,
	"testdata":     true,
	"__pycache__":  true,
	".next":        true,
	".nuxt":        true,
	".turbo":       true,
	".cache":       true,
}

// DetectModules walks rootDir (up to depth 4) and returns all directories
// containing go.mod, package.json, composer.json, or pyproject.toml.
func DetectModules(rootDir string) []Module {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		absRoot = rootDir
	}
	byDir := map[string][]string{}
	_ = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash != "." {
			name := d.Name()
			if monorepoSkipDirs[name] || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			depth := strings.Count(relSlash, "/") + 1
			if depth > 4 {
				return filepath.SkipDir
			}
		}
		for _, m := range moduleManifests {
			if has(path, m) {
				byDir[relSlash] = append(byDir[relSlash], m)
			}
		}
		return nil
	})
	if len(byDir) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	out := make([]Module, 0, len(dirs))
	for _, d := range dirs {
		ms := byDir[d]
		sort.Strings(ms)
		out = append(out, Module{RelDir: d, Manifests: ms})
	}
	return out
}

// SubModules returns all detected modules strictly below rootDir (RelDir != ".").
func SubModules(rootDir string) []Module {
	all := DetectModules(rootDir)
	var subs []Module
	for _, m := range all {
		if m.RelDir != "." {
			subs = append(subs, m)
		}
	}
	return subs
}

// GitChangedFiles returns the sorted, deduplicated list of changed & untracked
// file paths (relative to dir) in a git repository.
func GitChangedFiles(dir string) ([]string, bool) {
	if _, err := gitCmdOut(dir, "rev-parse", "--is-inside-work-tree"); err != nil {
		return nil, false
	}
	seen := map[string]bool{}
	addLines := func(raw string) {
		for _, ln := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
			p := filepath.ToSlash(strings.TrimSpace(ln))
			if p != "" {
				seen[p] = true
			}
		}
	}
	if out, err := gitCmdOut(dir, "diff", "--name-only", "HEAD"); err == nil {
		addLines(out)
	} else if out, err := gitCmdOut(dir, "diff", "--name-only"); err == nil {
		addLines(out)
	}
	if out, err := gitCmdOut(dir, "diff", "--cached", "--name-only"); err == nil {
		addLines(out)
	}
	if out, err := gitCmdOut(dir, "ls-files", "--others", "--exclude-standard"); err == nil {
		addLines(out)
	}
	files := make([]string, 0, len(seen))
	for f := range seen {
		files = append(files, f)
	}
	sort.Strings(files)
	return files, true
}

func gitCmdOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	b, err := cmd.Output()
	return strings.TrimSpace(string(b)), err
}

var rootConfigNames = map[string]bool{
	"Makefile":            true,
	"makefile":            true,
	"GNUmakefile":         true,
	"go.work":             true,
	"go.work.sum":         true,
	"go.mod":              true,
	"go.sum":              true,
	"package.json":        true,
	"package-lock.json":   true,
	"pnpm-workspace.yaml": true,
	"pnpm-lock.yaml":      true,
	"yarn.lock":           true,
	"turbo.json":          true,
	"nx.json":             true,
	"lerna.json":          true,
	"composer.json":       true,
	"composer.lock":       true,
	"pyproject.toml":      true,
	"Cargo.toml":          true,
	"Cargo.lock":          true,
	"tsconfig.json":       true,
	".golangci.yml":       true,
	".golangci.yaml":      true,
}

// IsRootConfigFile reports whether relPath is a root-level configuration or
// workspace file whose modification should trigger root/full verification.
func IsRootConfigFile(relPath string) bool {
	p := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, ".github/") {
		return true
	}
	if !strings.Contains(p, "/") {
		if rootConfigNames[p] {
			return true
		}
		low := strings.ToLower(p)
		if strings.HasPrefix(low, "eslint.config.") || strings.HasPrefix(low, ".eslintrc") || strings.HasPrefix(low, "tsconfig.") {
			return true
		}
	}
	return false
}

// DetectForChanges detects a changed-files-aware verification plan for rootDir.
// Overrides (ORBIT_VERIFY / overrideCmd) always take precedence.
func DetectForChanges(rootDir, overrideCmd string) Plan {
	if strings.TrimSpace(os.Getenv("ORBIT_VERIFY")) != "" || strings.TrimSpace(overrideCmd) != "" {
		return DetectWithOverride(rootDir, overrideCmd)
	}
	changed, isGit := GitChangedFiles(rootDir)
	if !isGit {
		return DetectMonorepo(rootDir, overrideCmd, nil)
	}
	return DetectMonorepo(rootDir, overrideCmd, changed)
}

// DetectMonorepo builds a verification plan aware of multi-module repositories.
// When sub-modules exist and changedFiles only touch specific sub-modules,
// verification steps run only in the affected sub-modules. If a root config
// file (or root-only file) changed, it falls back to the root verifier (or all
// sub-modules when no root verifier exists).
func DetectMonorepo(rootDir, overrideCmd string, changedFiles []string) Plan {
	if strings.TrimSpace(os.Getenv("ORBIT_VERIFY")) != "" || strings.TrimSpace(overrideCmd) != "" {
		return DetectWithOverride(rootDir, overrideCmd)
	}
	subs := SubModules(rootDir)
	if len(subs) == 0 {
		return DetectWithOverride(rootDir, "")
	}

	rootPlan := DetectWithOverride(rootDir, "")
	if len(changedFiles) == 0 {
		if len(rootPlan.Steps) > 0 {
			return rootPlan
		}
		return buildSubmodulesPlan(rootDir, subs)
	}

	// Check if any root config file changed -> fallback to root verifier.
	for _, f := range changedFiles {
		if IsRootConfigFile(f) {
			if len(rootPlan.Steps) > 0 {
				return rootPlan
			}
			return buildSubmodulesPlan(rootDir, subs)
		}
	}

	// Map each changed file to its deepest enclosing sub-module.
	affectedMap := map[string]Module{}
	hasUnmatchedRootFile := false
	for _, raw := range changedFiles {
		f := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(raw), "./"))
		if f == "" {
			continue
		}
		var best *Module
		for i := range subs {
			m := subs[i]
			if f == m.RelDir || strings.HasPrefix(f, m.RelDir+"/") {
				if best == nil || len(m.RelDir) > len(best.RelDir) {
					cp := m
					best = &cp
				}
			}
		}
		if best != nil {
			affectedMap[best.RelDir] = *best
		} else {
			hasUnmatchedRootFile = true
		}
	}

	if hasUnmatchedRootFile && len(rootPlan.Steps) > 0 && len(affectedMap) == 0 {
		return rootPlan
	}
	if len(affectedMap) == 0 {
		if len(rootPlan.Steps) > 0 {
			return rootPlan
		}
		return buildSubmodulesPlan(rootDir, subs)
	}

	dirs := make([]string, 0, len(affectedMap))
	for d := range affectedMap {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	affected := make([]Module, 0, len(dirs))
	for _, d := range dirs {
		affected = append(affected, affectedMap[d])
	}
	plan := buildSubmodulesPlan(rootDir, affected)
	if hasUnmatchedRootFile && len(rootPlan.Steps) > 0 {
		// Also include root steps if root files changed alongside sub-module files.
		plan.Stacks = mergeUniqueStrings(plan.Stacks, rootPlan.Stacks)
		plan.Steps = append(plan.Steps, rootPlan.Steps...)
	}
	if len(plan.Steps) == 0 && len(rootPlan.Steps) > 0 {
		return rootPlan
	}
	return plan
}

func buildSubmodulesPlan(rootDir string, mods []Module) Plan {
	var plan Plan
	stackSeen := map[string]bool{}
	for _, m := range mods {
		modDir := filepath.Join(rootDir, filepath.FromSlash(m.RelDir))
		subPlan := DetectWithOverride(modDir, "")
		for _, st := range subPlan.Stacks {
			if !stackSeen[st] {
				stackSeen[st] = true
				plan.Stacks = append(plan.Stacks, st)
			}
		}
		for _, step := range subPlan.Steps {
			step.Name = "[" + m.RelDir + "] " + step.Name
			step.Dir = modDir
			plan.Steps = append(plan.Steps, step)
		}
	}
	if len(mods) > 0 && !stackSeen["monorepo"] {
		plan.Stacks = append([]string{"monorepo"}, plan.Stacks...)
	}
	return plan
}

func mergeUniqueStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string(nil), a...), b...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

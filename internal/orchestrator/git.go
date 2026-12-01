package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// GitDiff returns the full working-tree diff against HEAD (falls back to the
// unstaged diff in repositories without commits).
func GitDiff(dir string) string {
	if out, err := gitOut(dir, "-c", "color.ui=never", "diff", "HEAD", "--no-ext-diff"); err == nil {
		return out
	}
	out, _ := gitOut(dir, "-c", "color.ui=never", "diff", "--no-ext-diff")
	return out
}

// GitDiffStat returns `git diff --stat` plus untracked files.
func GitDiffStat(dir string) string {
	stat, err := gitOut(dir, "diff", "HEAD", "--stat")
	if err != nil {
		stat, _ = gitOut(dir, "diff", "--stat")
	}
	var b strings.Builder
	b.WriteString(stat)
	if u := Untracked(dir); len(u) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		for _, f := range u {
			b.WriteString(" ?? ")
			b.WriteString(f)
			b.WriteByte('\n')
		}
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return "(no changes)"
	}
	return s
}

// GitDirtyCounts returns (staged, modified, untracked) file counts from `git status --porcelain`.
func GitDirtyCounts(dir string) (staged, modified, untracked int) {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	raw, err := cmd.Output()
	out := strings.TrimRight(string(raw), "\r\n")
	if err != nil || out == "" {
		return 0, 0, 0
	}
	for ln := range strings.SplitSeq(out, "\n") {
		if len(ln) < 2 {
			continue
		}
		x, y := ln[0], ln[1]
		if x == '?' && y == '?' {
			untracked++
			continue
		}
		if x != ' ' && x != '?' {
			staged++
		}
		if y != ' ' && y != '?' {
			modified++
		}
	}
	return staged, modified, untracked
}

// Untracked lists new files not ignored by .gitignore.
func Untracked(dir string) []string {
	out, err := gitOut(dir, "ls-files", "--others", "--exclude-standard")
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// UntrackedContents renders new text files (bounded), so the reviewer sees
// files that `git diff` does not show. The index is never touched.
func UntrackedContents(dir string, maxTotal int) string {
	var b strings.Builder
	for _, f := range Untracked(dir) {
		if b.Len() >= maxTotal {
			b.WriteString("\n…(remaining files truncated; inspect directly in repo)\n")
			break
		}
		p := filepath.Join(dir, f)
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() > 64*1024 {
			fmt.Fprintf(&b, "\n### %s (skipped: too large or not a file)\n", f)
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil || !utf8.Valid(data) {
			continue
		}
		fmt.Fprintf(&b, "\n### %s\n```\n%s\n```\n", f, data)
	}
	return strings.TrimSpace(b.String())
}

// CreateGitSnapshot captures the current working tree (tracked + untracked
// non-ignored files) as an unreferenced commit object using a temporary index,
// without modifying HEAD, git log, git stash list, or the user's index.
func CreateGitSnapshot(repoRoot string, iter int) (hash string, retErr error) {
	gitDir, err := gitOut(repoRoot, "rev-parse", "--git-dir")
	if err != nil || gitDir == "" {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoRoot, gitDir)
	}

	tmpIdx, err := os.CreateTemp("", "orbit-idx-*")
	if err != nil {
		return "", err
	}
	tmpIdxPath := tmpIdx.Name()
	defer func() {
		if rerr := os.Remove(tmpIdxPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) && retErr == nil {
			retErr = rerr
		}
	}()

	// Start from existing index if present, else empty index.
	realIdx := filepath.Join(gitDir, "index")
	if data, err := os.ReadFile(realIdx); err == nil {
		if _, werr := tmpIdx.Write(data); werr != nil {
			return "", errors.Join(werr, tmpIdx.Close())
		}
		if cerr := tmpIdx.Close(); cerr != nil {
			return "", cerr
		}
	} else {
		if cerr := tmpIdx.Close(); cerr != nil {
			return "", cerr
		}
		if rerr := os.Remove(tmpIdxPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return "", rerr
		}
	}

	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIdxPath}
	if _, err := gitOutEnv(repoRoot, idxEnv, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add snapshot: %w", err)
	}
	tree, err := gitOutEnv(repoRoot, idxEnv, "write-tree")
	if err != nil || tree == "" {
		return "", fmt.Errorf("git write-tree snapshot: %w", err)
	}

	msg := fmt.Sprintf("orbit snapshot iter %d (%s)", iter, time.Now().Format(time.RFC3339))
	if head, err := gitOut(repoRoot, "rev-parse", "--verify", "HEAD"); err == nil && head != "" {
		return gitOut(repoRoot, "commit-tree", tree, "-p", head, "-m", msg)
	}
	return gitOut(repoRoot, "commit-tree", tree, "-m", msg)
}

// RestoreGitSnapshot restores the working tree to a previously created
// snapshot commit hash without modifying HEAD or git log.
func RestoreGitSnapshot(repoRoot, hash string) error {
	if hash == "" {
		return fmt.Errorf("snapshot hash is empty")
	}
	typ, err := gitOut(repoRoot, "cat-file", "-t", hash)
	if err != nil || typ != "commit" {
		return fmt.Errorf("invalid snapshot %s: %v", hash, err)
	}

	snapFilesOut, err := gitOutRaw(repoRoot, nil, "ls-tree", "-r", "--name-only", "-z", hash)
	if err != nil {
		return fmt.Errorf("failed to read snapshot tree: %w", err)
	}
	snapSet := map[string]bool{}
	for _, f := range splitNull(snapFilesOut) {
		snapSet[f] = true
	}

	curFilesOut, err := gitOutRaw(repoRoot, nil, "ls-files", "-co", "--exclude-standard", "-z")
	if err == nil {
		for _, f := range splitNull(curFilesOut) {
			if !snapSet[f] {
				p := filepath.Join(repoRoot, filepath.FromSlash(f))
				_ = os.Remove(p)
				pruneEmptyParents(filepath.Dir(p), repoRoot)
			}
		}
	}

	if len(snapSet) > 0 {
		if _, err := gitOut(repoRoot, "restore", "--source="+hash, "--worktree", "--", "."); err != nil {
			return fmt.Errorf("failed to restore snapshot %s: %w", hash, err)
		}
	}
	return nil
}

func pruneEmptyParents(dir, stopAt string) {
	stopClean := filepath.Clean(stopAt)
	for {
		clean := filepath.Clean(dir)
		if clean == stopClean || clean == "." || clean == string(filepath.Separator) {
			return
		}
		ents, err := os.ReadDir(clean)
		if err != nil || len(ents) > 0 {
			return
		}
		if err := os.Remove(clean); err != nil {
			return
		}
		dir = filepath.Dir(clean)
	}
}

func splitNull(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func gitOutEnv(dir string, extraEnv []string, args ...string) (string, error) {
	out, err := gitOutRaw(dir, extraEnv, args...)
	return strings.TrimSpace(out), err
}

func gitOutRaw(dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	env := append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.Output()
	return string(out), err
}

// ListRepoFiles returns non-ignored files in dir (ignoring .git/, vendor/,
// node_modules/), sorted alphabetically and capped at 5000 entries.
func ListRepoFiles(dir string, isGit bool) []string {
	const maxFiles = 5000
	var files []string
	if isGit {
		if out, err := gitOutRaw(dir, nil, "ls-files", "-co", "--exclude-standard", "-z"); err == nil {
			for _, f := range splitNull(out) {
				if isSkippedRepoPath(f) {
					continue
				}
				files = append(files, f)
				if len(files) >= maxFiles {
					break
				}
			}
			sort.Strings(files)
			return files
		}
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == ".venv" || name == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if isSkippedRepoPath(relSlash) {
			return nil
		}
		files = append(files, relSlash)
		if len(files) >= maxFiles {
			return fs.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func isSkippedRepoPath(p string) bool {
	p = filepath.ToSlash(strings.TrimPrefix(p, "./"))
	for _, prefix := range []string{".git/", "vendor/", "node_modules/"} {
		if strings.HasPrefix(p, prefix) || strings.Contains(p, "/"+prefix) {
			return true
		}
	}
	return p == ".git" || p == "vendor" || p == "node_modules"
}

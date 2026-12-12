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

// GitDiffFromSnapshot returns the working-tree diff (tracked + untracked
// non-ignored files) relative to a previously captured snapshot commit hash,
// using a temporary index so `.git/index` is never modified and untracked files
// in the snapshot do not appear as phantom deletions. Returns "" if hash is
// empty or invalid.
func GitDiffFromSnapshot(dir, snapshotHash string) string {
	snapshotHash = strings.TrimSpace(snapshotHash)
	if snapshotHash == "" {
		return ""
	}
	out, err := withSnapshotIndex(dir, func(repoRoot string, idxEnv []string) (string, error) {
		if _, err := gitOutEnv(repoRoot, idxEnv, "add", "-A"); err != nil {
			return "", err
		}
		return gitOutEnv(repoRoot, idxEnv, "-c", "color.ui=never", "diff", "--cached", snapshotHash, "--no-ext-diff")
	})
	if err != nil {
		return ""
	}
	return out
}

// GitChangedFilesSinceSnapshot returns sorted, slash-normalized repo-relative
// paths of files changed between snapshotHash and the current working tree
// (tracked + untracked non-ignored files) without modifying `.git/index`.
func GitChangedFilesSinceSnapshot(dir, snapshotHash string) []string {
	snapshotHash = strings.TrimSpace(snapshotHash)
	if snapshotHash == "" {
		return nil
	}
	raw, err := withSnapshotIndex(dir, func(repoRoot string, idxEnv []string) (string, error) {
		if _, err := gitOutEnv(repoRoot, idxEnv, "add", "-A"); err != nil {
			return "", err
		}
		return gitOutRaw(repoRoot, idxEnv, "diff", "--cached", "--name-only", "-z", snapshotHash)
	})
	if err != nil || raw == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, f := range splitNull(raw) {
		f = filepath.ToSlash(strings.TrimSpace(f))
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// GitStagedDiff returns the diff of currently staged changes (`git diff --cached`).
func GitStagedDiff(dir string) (string, error) {
	out, err := gitCombined(dir, nil, "-c", "color.ui=never", "diff", "--cached", "--no-ext-diff")
	if err != nil {
		return "", fmt.Errorf("git staged diff: %w (%s)", err, out)
	}
	return out, nil
}

// GitBranchDiff returns the diff between base and HEAD (`base...HEAD`, falling
// back to `base..HEAD`). When base is empty, it auto-resolves origin/HEAD, main,
// or master.
func GitBranchDiff(dir, base string) (string, error) {
	base = strings.TrimSpace(base)
	if strings.HasPrefix(base, "-") {
		return "", fmt.Errorf("invalid branch ref %q", base)
	}
	if base == "" {
		base = resolveDefaultBaseBranch(dir)
		if base == "" {
			return "", errors.New("could not determine base branch; pass `branch <base>` explicitly")
		}
	}
	out, err := gitCombined(dir, nil, "-c", "color.ui=never", "diff", "--no-ext-diff", base+"...HEAD")
	if err != nil {
		out2, err2 := gitCombined(dir, nil, "-c", "color.ui=never", "diff", "--no-ext-diff", base+"..HEAD")
		if err2 != nil {
			return "", fmt.Errorf("git branch diff against %s: %w (%s)", base, err2, out2)
		}
		return out2, nil
	}
	return out, nil
}

func resolveDefaultBaseBranch(dir string) string {
	if ref, err := gitOut(dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		if _, verr := gitOut(dir, "rev-parse", "--verify", "--quiet", ref); verr == nil {
			return ref
		}
	}
	for _, cand := range []string{"main", "master", "origin/main", "origin/master"} {
		if _, err := gitOut(dir, "rev-parse", "--verify", "--quiet", cand); err == nil {
			return cand
		}
	}
	return ""
}

// GitCommitFiles selectively stages only the specified repo-relative files and
// commits them with message, returning the resulting short commit hash.
func GitCommitFiles(dir string, files []string, message string) (string, error) {
	if len(files) == 0 {
		return "", errors.New("no files specified to commit")
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return "", errors.New("commit message is empty")
	}
	repoRoot, err := gitOut(dir, "rev-parse", "--show-toplevel")
	if err != nil || repoRoot == "" {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}

	seen := map[string]bool{}
	gitPaths := make([]string, 0, len(files))
	for _, f := range files {
		gp, err := canonicalRepoFilePath(absRoot, f)
		if err != nil {
			return "", err
		}
		if gp == "." {
			return "", fmt.Errorf("directory path %q cannot be passed directly to git commit", f)
		}
		if st, serr := os.Lstat(filepath.Join(absRoot, filepath.FromSlash(gp))); serr == nil && st.IsDir() {
			return "", fmt.Errorf("directory path %q cannot be passed directly to git commit", f)
		}
		if !seen[gp] {
			seen[gp] = true
			gitPaths = append(gitPaths, gp)
		}
	}

	addArgs := append([]string{"--literal-pathspecs", "add", "-A", "--"}, gitPaths...)
	if out, err := gitCombined(absRoot, nil, addArgs...); err != nil {
		return "", fmt.Errorf("git add failed: %w (%s)", err, out)
	}

	if _, headErr := gitOut(absRoot, "rev-parse", "--verify", "HEAD"); headErr == nil {
		commitArgs := append([]string{"--literal-pathspecs", "commit", "--only", "-m", message, "--"}, gitPaths...)
		if out, err := gitCombined(absRoot, nil, commitArgs...); err != nil {
			return "", fmt.Errorf("git commit failed: %w (%s)", err, out)
		}
	} else {
		if out, err := gitCombined(absRoot, nil, "commit", "-m", message); err != nil {
			return "", fmt.Errorf("git commit failed: %w (%s)", err, out)
		}
	}

	hash, err := gitOut(absRoot, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read commit hash: %w", err)
	}
	return hash, nil
}

// canonicalRepoFilePath cleans raw against absRoot, rejects git pathspec magic
// and paths escaping absRoot, and returns a slash-normalized repo-relative path
// ("." for repo root).
func canonicalRepoFilePath(absRoot, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty file path")
	}
	if strings.HasPrefix(trimmed, ":(") || strings.HasPrefix(trimmed, ":!") || strings.HasPrefix(trimmed, ":^") || strings.HasPrefix(trimmed, ":/") {
		return "", fmt.Errorf("git pathspec magic %q is not allowed", raw)
	}
	var absTarget string
	if filepath.IsAbs(trimmed) {
		absTarget = filepath.Clean(trimmed)
	} else {
		absTarget = filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(trimmed)))
	}
	relCheck, err := filepath.Rel(absRoot, absTarget)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes repository root", raw)
	}
	return filepath.ToSlash(relCheck), nil
}

func withSnapshotIndex(dir string, fn func(repoRoot string, idxEnv []string) (string, error)) (string, error) {
	repoRoot, err := gitOut(dir, "rev-parse", "--show-toplevel")
	if err != nil || repoRoot == "" {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	gitDir, err := gitOut(repoRoot, "rev-parse", "--git-dir")
	if err != nil || gitDir == "" {
		return "", fmt.Errorf("resolve git-dir: %w", err)
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoRoot, gitDir)
	}

	tmpIdx, err := os.CreateTemp("", "orbit-diff-idx-*")
	if err != nil {
		return "", err
	}
	tmpIdxPath := tmpIdx.Name()
	defer func() { _ = os.Remove(tmpIdxPath) }()

	// Seed from the real index if present; otherwise remove the empty file so
	// git initializes a fresh temporary index cleanly.
	realIdx := filepath.Join(gitDir, "index")
	if data, rerr := os.ReadFile(realIdx); rerr == nil {
		if _, werr := tmpIdx.Write(data); werr != nil {
			_ = tmpIdx.Close()
			return "", werr
		}
		if cerr := tmpIdx.Close(); cerr != nil {
			return "", cerr
		}
	} else {
		_ = tmpIdx.Close()
		_ = os.Remove(tmpIdxPath)
	}

	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIdxPath}
	return fn(repoRoot, idxEnv)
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
	idArgs := []string{"-c", "user.name=orbit", "-c", "user.email=snapshot@orbit.local", "commit-tree", tree}
	if head, err := gitOut(repoRoot, "rev-parse", "--verify", "HEAD"); err == nil && head != "" {
		idArgs = append(idArgs, "-p", head)
	}
	idArgs = append(idArgs, "-m", msg)
	return gitOut(repoRoot, idArgs...)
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

func gitCombined(dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	env := append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// ChangedFile represents a modified, staged, deleted, or untracked file in git.
type ChangedFile struct {
	Path   string `json:"path"`
	Status string `json:"status"` // M, A, D, R, ??, etc.
}

// GitChangedFiles lists all modified, staged, deleted, and untracked files
// (repo-root relative, sorted by path) using `git status --porcelain -z -uall`.
func GitChangedFiles(dir string) []ChangedFile {
	raw, err := gitOutRaw(dir, nil, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil || raw == "" {
		return nil
	}
	parts := strings.Split(raw, "\x00")
	seen := map[string]bool{}
	var out []ChangedFile
	for i := 0; i < len(parts); i++ {
		entry := parts[i]
		if len(entry) < 4 {
			continue
		}
		xy := entry[:2]
		path := entry[3:]
		if xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C' {
			// Next NUL-delimited entry is the original path; skip it.
			i++
		}
		path = filepath.ToSlash(strings.TrimSpace(path))
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		st := normalizeGitStatus(xy)
		out = append(out, ChangedFile{Path: path, Status: st})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func normalizeGitStatus(xy string) string {
	if xy == "??" {
		return "??"
	}
	if strings.Contains(xy, "D") {
		return "D"
	}
	if strings.Contains(xy, "R") {
		return "R"
	}
	if strings.Contains(xy, "A") {
		return "A"
	}
	if strings.Contains(xy, "M") {
		return "M"
	}
	return strings.TrimSpace(xy)
}

// GitDiffFile returns the working-tree diff for a single file (or a preview if untracked).
func GitDiffFile(dir, relPath string) string {
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if relPath == "" {
		return ""
	}
	if out, err := gitOut(dir, "-c", "color.ui=never", "diff", "HEAD", "--no-ext-diff", "--", relPath); err == nil && strings.TrimSpace(out) != "" {
		return out
	}
	if out, err := gitOut(dir, "-c", "color.ui=never", "diff", "--no-ext-diff", "--", relPath); err == nil && strings.TrimSpace(out) != "" {
		return out
	}
	// Might be an untracked file: preview its content.
	full := filepath.Join(dir, filepath.FromSlash(relPath))
	st, err := os.Stat(full)
	if err != nil || st.IsDir() || st.Size() > 64*1024 {
		return ""
	}
	data, err := os.ReadFile(full)
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file (untracked)\n--- /dev/null\n+++ b/%s\n", relPath, relPath, relPath)
	for _, ln := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		b.WriteByte('+')
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	return b.String()
}

// RevertFile restores a single file inside repoRoot to snapshotHash (when non-empty)
// or HEAD without modifying HEAD, git log, or other files in the working tree.
func RevertFile(repoRoot, relPath, snapshotHash string) error {
	cleanRel := normalizeRelPath(relPath)
	if cleanRel == "" {
		return errors.New("empty file path")
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return err
	}
	absTarget := filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(cleanRel)))
	relCheck, err := filepath.Rel(absRoot, absTarget)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path %q escapes repository root", relPath)
	}
	gitPath := filepath.ToSlash(relCheck)

	source := "HEAD"
	if strings.TrimSpace(snapshotHash) != "" {
		source = strings.TrimSpace(snapshotHash)
	}
	// Check if gitPath exists in the target commit/snapshot.
	if _, err := gitOut(absRoot, "cat-file", "-e", source+":"+gitPath); err == nil {
		if source == "HEAD" {
			if _, rerr := gitOut(absRoot, "restore", "--source=HEAD", "--staged", "--worktree", "--", gitPath); rerr != nil {
				if _, cerr := gitOut(absRoot, "checkout", "HEAD", "--", gitPath); cerr != nil {
					return fmt.Errorf("failed to revert %s from HEAD: %w", gitPath, rerr)
				}
			}
			return nil
		}
		_, _ = gitOut(absRoot, "reset", "-q", "HEAD", "--", gitPath)
		if _, rerr := gitOut(absRoot, "restore", "--source="+source, "--worktree", "--", gitPath); rerr != nil {
			return fmt.Errorf("failed to restore %s from snapshot %s: %w", gitPath, short(source), rerr)
		}
		return nil
	}

	// File did not exist in source commit/snapshot — unstage (if staged) and remove from worktree.
	_, _ = gitOut(absRoot, "rm", "--cached", "-f", "--ignore-unmatch", "--", gitPath)
	if err := os.Remove(absTarget); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove %s: %w", gitPath, err)
	}
	pruneEmptyParents(filepath.Dir(absTarget), absRoot)
	return nil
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

package orchestrator

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// WorktreeInfo describes one entry from `git worktree list --porcelain`.
type WorktreeInfo struct {
	Path    string
	Head    string
	Branch  string
	Bare    bool
	Current bool
}

// ListWorktrees parses `git worktree list --porcelain` for the repository.
func ListWorktrees(dir string) ([]WorktreeInfo, error) {
	out, err := gitOut(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w", err)
	}
	curRoot, _ := gitOut(dir, "rev-parse", "--show-toplevel")
	curClean := filepath.Clean(curRoot)

	var list []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur != nil && cur.Path != "" {
			if curClean != "" && filepath.Clean(cur.Path) == curClean {
				cur.Current = true
			}
			list = append(list, *cur)
		}
		cur = nil
	}
	for ln := range strings.SplitSeq(strings.ReplaceAll(out, "\r", ""), "\n") {
		trim := strings.TrimSpace(ln)
		if trim == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(trim, "worktree "):
			flush()
			cur = &WorktreeInfo{Path: strings.TrimSpace(strings.TrimPrefix(trim, "worktree "))}
		case cur == nil:
		case strings.HasPrefix(trim, "HEAD "):
			h := strings.TrimSpace(strings.TrimPrefix(trim, "HEAD "))
			if len(h) > 8 {
				h = h[:8]
			}
			cur.Head = h
		case strings.HasPrefix(trim, "branch "):
			b := strings.TrimSpace(strings.TrimPrefix(trim, "branch "))
			cur.Branch = strings.TrimPrefix(b, "refs/heads/")
		case trim == "bare":
			cur.Bare = true
		case trim == "detached":
			if cur.Branch == "" {
				cur.Branch = "(detached)"
			}
		}
	}
	flush()
	return list, nil
}

// AddWorktree creates a git worktree for branch at targetPath (defaulting to a
// sibling folder `../<repo>-<branch>` outside the repository root).
func AddWorktree(repo RepoInfo, branch, targetPath string) (string, error) {
	if !repo.IsGit {
		return "", ErrNotGitRepo
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "", errors.New("pemakaian: /worktree add <branch> [path]")
	}
	dst := strings.TrimSpace(targetPath)
	if dst == "" {
		parent := filepath.Dir(repo.Root)
		safe := strings.NewReplacer("/", "-", " ", "-", ":", "-").Replace(branch)
		dst = filepath.Join(parent, filepath.Base(repo.Root)+"-"+safe)
	} else if !filepath.IsAbs(dst) {
		dst = filepath.Join(repo.Cwd, dst)
	}

	// Check if local branch already exists.
	branchExists := false
	if _, err := gitOut(repo.Root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		branchExists = true
	}
	var args []string
	if branchExists {
		args = []string{"worktree", "add", dst, branch}
	} else {
		args = []string{"worktree", "add", "-b", branch, dst}
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = repo.Root
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("git worktree add: %s", msg)
		}
		return "", fmt.Errorf("git worktree add: %w", err)
	}
	return dst, nil
}

// RemoveWorktree removes a linked git worktree safely.
func RemoveWorktree(repo RepoInfo, targetPath string) error {
	if !repo.IsGit {
		return ErrNotGitRepo
	}
	dst := strings.TrimSpace(targetPath)
	if dst == "" {
		return errors.New("pemakaian: /worktree remove <path>")
	}
	cmd := exec.Command("git", "worktree", "remove", dst)
	cmd.Dir = repo.Root
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("git worktree remove: %s", msg)
		}
		return fmt.Errorf("git worktree remove: %w", err)
	}
	return nil
}

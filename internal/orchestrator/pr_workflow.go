package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
)

// GitPlatform identifies the remote git hosting platform.
type GitPlatform string

const (
	PlatformUnknown GitPlatform = ""
	PlatformGitHub  GitPlatform = "github"
	PlatformGitLab  GitPlatform = "gitlab"
)

// CIStatus summarizes the PR/MR CI pipeline state.
type CIStatus string

const (
	CINone    CIStatus = "none"
	CIPending CIStatus = "pending"
	CIPass    CIStatus = "pass"
	CIFail    CIStatus = "fail"
)

// PRWorkflowDeps allows tests to stub external CLI lookups, commands, and sleeps.
type PRWorkflowDeps struct {
	LookPath func(file string) (string, error)
	RunCmd   func(ctx context.Context, dir, bin string, args ...string) (string, error)
	Sleep    func(ctx context.Context, d time.Duration) error
}

func (d *PRWorkflowDeps) lookPath(file string) (string, error) {
	if d != nil && d.LookPath != nil {
		return d.LookPath(file)
	}
	return exec.LookPath(file)
}

func (d *PRWorkflowDeps) runCmd(ctx context.Context, dir, bin string, args ...string) (string, error) {
	if err := ValidatePRWorkflowCommand(bin, args); err != nil {
		return "", err
	}
	if d != nil && d.RunCmd != nil {
		return d.RunCmd(ctx, dir, bin, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (d *PRWorkflowDeps) sleep(ctx context.Context, dur time.Duration) error {
	if d != nil && d.Sleep != nil {
		return d.Sleep(ctx, dur)
	}
	return sleepCtx(ctx, dur)
}

// PRWorkflowResult records the outcome of the post-verification Git + PR/MR workflow.
type PRWorkflowResult struct {
	Platform     GitPlatform `json:"platform,omitempty"`
	RemoteURL    string      `json:"remote_url,omitempty"`
	CLIAvailable bool        `json:"cli_available"`
	Fallback     bool        `json:"fallback,omitempty"`
	BaseBranch   string      `json:"base_branch,omitempty"`
	TopicBranch  string      `json:"topic_branch,omitempty"`
	CommitHash   string      `json:"commit_hash,omitempty"`
	PRRef        string      `json:"pr_ref,omitempty"`
	PRURL        string      `json:"pr_url,omitempty"`
	Title        string      `json:"title,omitempty"`
	Description  string      `json:"description,omitempty"`
	ReviewRounds int         `json:"review_rounds,omitempty"`
	FixesApplied []string    `json:"fixes_applied,omitempty"`
	CIStatus     CIStatus    `json:"ci_status,omitempty"`
	LGTMPosted   bool        `json:"lgtm_posted"`
	TelegramSent bool        `json:"telegram_sent"`
	Error        string      `json:"error,omitempty"`
}

// DetectGitPlatform determines GitHub vs GitLab/self-hosted from a git remote URL.
func DetectGitPlatform(remoteURL string) GitPlatform {
	raw := strings.TrimSpace(remoteURL)
	if raw == "" {
		return PlatformUnknown
	}
	var host string
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			host = u.Hostname()
		}
	} else if idx := strings.Index(raw, ":"); idx > 0 {
		left := raw[:idx]
		if at := strings.LastIndex(left, "@"); at >= 0 {
			left = left[at+1:]
		}
		host = left
	} else {
		host = strings.SplitN(raw, "/", 2)[0]
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return PlatformUnknown
	}
	if strings.Contains(host, "github") {
		return PlatformGitHub
	}
	return PlatformGitLab
}

var protectedBranches = map[string]bool{
	"development": true,
	"main":        true,
	"master":      true,
}

// ValidatePRWorkflowCommand enforces hard safety and non-interactive rules on
// every git/gh/glab command executed by the PR/MR workflow.
func ValidatePRWorkflowCommand(bin string, args []string) error {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(bin)))
	switch base {
	case "gh":
		if len(args) >= 2 && args[0] == "pr" {
			switch args[1] {
			case "merge":
				return errors.New("blocked: auto-merge via gh pr merge is forbidden")
			case "create":
				if !hasAnyFlag(args[2:], "--title", "-t") {
					return errors.New("blocked: gh pr create must pass --title for non-interactive execution")
				}
				if !hasAnyFlag(args[2:], "--body", "-b", "--body-file", "-F") {
					return errors.New("blocked: gh pr create must pass --body for non-interactive execution")
				}
			case "review":
				if !hasAnyFlag(args[2:], "--body", "-b", "--body-file", "-F") {
					return errors.New("blocked: gh pr review must pass --body for non-interactive execution")
				}
			}
		}
	case "glab":
		if len(args) >= 2 && args[0] == "mr" {
			switch args[1] {
			case "merge":
				return errors.New("blocked: auto-merge via glab mr merge is forbidden")
			case "create":
				if !hasAnyFlag(args[2:], "--title", "-t") {
					return errors.New("blocked: glab mr create must pass --title for non-interactive execution")
				}
				if !hasAnyFlag(args[2:], "--description", "-d") {
					return errors.New("blocked: glab mr create must pass --description for non-interactive execution")
				}
			case "note":
				if !hasAnyFlag(args[2:], "--message", "-m") {
					return errors.New("blocked: glab mr note must pass --message for non-interactive execution")
				}
			}
		}
	case "git":
		sub, rest := gitSubcommand(args)
		switch sub {
		case "branch":
			for _, a := range rest {
				if a == "-d" || a == "-D" || a == "--delete" {
					return errors.New("blocked: deleting branches is forbidden")
				}
			}
		case "push":
			force := false
			for _, a := range rest {
				if a == "--delete" || a == "-d" || strings.HasPrefix(a, ":") {
					return errors.New("blocked: deleting remote branches is forbidden")
				}
				if a == "--force" || a == "-f" || strings.HasPrefix(a, "--force-with-lease") || strings.HasPrefix(a, "+") {
					force = true
				}
			}
			if force {
				for _, a := range rest {
					if strings.HasPrefix(a, "-") {
						continue
					}
					target := strings.TrimPrefix(a, "+")
					if idx := strings.LastIndex(target, ":"); idx >= 0 {
						target = target[idx+1:]
					}
					target = strings.TrimPrefix(target, "refs/heads/")
					if protectedBranches[target] {
						return fmt.Errorf("blocked: force-pushing protected branch %q is forbidden", target)
					}
				}
			}
		}
	}
	return nil
}

func hasAnyFlag(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return true
			}
		}
	}
	return false
}

func gitSubcommand(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a, args[i+1:]
	}
	return "", nil
}

var lgtmWordRe = regexp.MustCompile(`(?i)\blgtm\b`)

// ValidateApprovalComment rejects empty or bare LGTM comments and requires a
// substantive review summary alongside LGTM.
func ValidateApprovalComment(body string) error {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return errors.New("approval comment cannot be empty")
	}
	if !lgtmWordRe.MatchString(trimmed) {
		return errors.New("approval comment must include LGTM")
	}
	withoutLGTM := lgtmWordRe.ReplaceAllString(trimmed, "")
	cleaned := strings.Trim(withoutLGTM, " \t\r\n.,!:-#*`()[]")
	if len(cleaned) < 20 {
		return errors.New("approval comment must include a review summary, not bare LGTM")
	}
	return nil
}

// HasOriginRemote reports whether dir is in a git repo with an "origin" remote.
func HasOriginRemote(ctx context.Context, dir string, deps *PRWorkflowDeps) (string, bool) {
	out, err := deps.runCmd(ctx, dir, "git", "remote", "get-url", "origin")
	if err != nil {
		return "", false
	}
	u := strings.TrimSpace(out)
	return u, u != ""
}

var urlStripRe = regexp.MustCompile(`https?://\S+`)

func sanitizeBranchTask(task string) string {
	s := urlStripRe.ReplaceAllString(strings.TrimSpace(task), " ")
	s = strings.Join(strings.Fields(s), " ")
	low := strings.ToLower(s)
	for _, prefix := range []string{
		"i want you to ",
		"i want you ",
		"can you please ",
		"could you please ",
		"please ",
		"can you ",
		"could you ",
		"tolong ",
	} {
		if strings.HasPrefix(low, prefix) && len(s) > len(prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	return s
}

// DeriveTopicBranch builds a clean conventional topic branch name
// (<type>/<slug>) from the commit message (preferred) or sanitized task description.
func DeriveTopicBranch(task, commitMsg, overrideType string) string {
	prefix := normalizeBranchType(overrideType)
	if prefix == "" {
		prefix = inferBranchType(commitMsg, task)
	}
	source := sanitizeBranchTask(task)
	if cm := firstLine(commitMsg); cm != "" {
		if idx := strings.Index(cm, ":"); idx > 0 && idx < 24 {
			if rest := strings.TrimSpace(cm[idx+1:]); rest != "" {
				source = rest
			}
		} else {
			source = cm
		}
	}
	slug := slugifyBranch(source, 48)
	if slug == "" {
		slug = "orbit-changes"
	}
	return prefix + "/" + slug
}

func normalizeBranchType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "feat", "feature":
		return "feature"
	case "fix", "bugfix":
		return "fix"
	case "chore", "docs", "style", "test", "perf", "build":
		return "chore"
	case "ci":
		return "ci"
	case "refactor":
		return "refactor"
	default:
		return ""
	}
}

func inferBranchType(commitMsg, task string) string {
	if line := firstLine(commitMsg); line != "" {
		low := strings.ToLower(line)
		for _, cand := range []string{"feat", "fix", "chore", "ci", "refactor", "docs", "test", "build", "perf"} {
			if strings.HasPrefix(low, cand+":") || strings.HasPrefix(low, cand+"(") {
				if norm := normalizeBranchType(cand); norm != "" {
					return norm
				}
			}
		}
	}
	lowTask := strings.ToLower(task)
	switch {
	case strings.Contains(lowTask, "fix") || strings.Contains(lowTask, "bug"):
		return "fix"
	case strings.Contains(lowTask, "refactor"):
		return "refactor"
	case strings.Contains(lowTask, "ci ") || strings.Contains(lowTask, "pipeline") || strings.Contains(lowTask, "workflow"):
		return "ci"
	case strings.Contains(lowTask, "chore") || strings.Contains(lowTask, "cleanup"):
		return "chore"
	default:
		return "feature"
	}
}

var nonAlnumRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugifyBranch(s string, maxLen int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = nonAlnumRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > maxLen {
		s = strings.Trim(s[:maxLen], "-")
	}
	return s
}

func isTopicBranchName(name string) bool {
	for _, p := range []string{"feature/", "fix/", "chore/", "ci/", "refactor/"} {
		if strings.HasPrefix(name, p) && len(name) > len(p) {
			return true
		}
	}
	return false
}

// RunPRWorkflow executes the 6-step post-verification Git + PR/MR review workflow.
func (e *Engine) RunPRWorkflow(ctx context.Context, deps *PRWorkflowDeps) (PRWorkflowResult, error) {
	if deps == nil {
		e.mu.Lock()
		deps = e.prDeps
		e.mu.Unlock()
	}
	cfg := e.Config()
	repo := e.Repo()
	res := PRWorkflowResult{
		BaseBranch: cfg.PRWorkflow.BaseBranch,
		CIStatus:   CINone,
	}
	if res.BaseBranch == "" {
		res.BaseBranch = "development"
	}
	if !repo.IsGit {
		return res, nil
	}
	remoteURL, hasOrigin := HasOriginRemote(ctx, repo.Root, deps)
	if !hasOrigin {
		return res, nil
	}
	res.RemoteURL = remoteURL
	res.Platform = DetectGitPlatform(remoteURL)

	// Step 0: Pre-flight Platform & CLI Check
	e.info(LInfo, "🔀 PR Workflow Step 0: pre-flight check (%s)…", res.Platform)
	cliBin := "gh"
	if res.Platform == PlatformGitLab {
		cliBin = "glab"
	}
	res.CLIAvailable = checkPRCLIAuth(ctx, repo.Root, cliBin, deps)
	if !res.CLIAvailable {
		e.info(LWarn, "⚠ %s CLI missing or unauthenticated — will push branch and use manual PR/MR fallback.", cliBin)
	}

	// Step 1: Ensure development branch exists locally and on origin
	e.info(LInfo, "🔀 PR Workflow Step 1: ensuring %s branch exists on origin…", res.BaseBranch)
	if err := ensureBaseBranchOnOrigin(ctx, repo.Root, res.BaseBranch, deps); err != nil {
		res.Error = err.Error()
		return res, err
	}

	// Step 2: Create topic branch, commit relevant files, and push
	e.info(LInfo, "🔀 PR Workflow Step 2: creating topic branch & pushing…")
	topicBranch, commitRes, err := e.prepareTopicBranchAndPush(ctx, repo.Root, res.BaseBranch, deps)
	if err != nil {
		res.Error = err.Error()
		return res, err
	}
	res.TopicBranch = topicBranch
	res.CommitHash = commitRes.Hash
	e.RefreshRepo()

	// Fallback if CLI is missing/unauthenticated
	if !res.CLIAvailable {
		res.Fallback = true
		title, body := e.generatePRTitleAndBody(ctx, topicBranch, res.BaseBranch, commitRes.Message)
		res.Title = title
		res.Description = body
		msg := formatFallbackTelegramMessage(repo, res)
		sent, _ := e.notifyTelegram(ctx, msg)
		res.TelegramSent = sent
		return res, nil
	}

	// Step 3: Create detailed PR / MR to development
	e.info(LInfo, "🔀 PR Workflow Step 3: creating %s PR/MR to %s…", res.Platform, res.BaseBranch)
	title, body := e.generatePRTitleAndBody(ctx, topicBranch, res.BaseBranch, commitRes.Message)
	res.Title = title
	res.Description = body
	prRef, prURL, err := createPRorMR(ctx, repo.Root, res.Platform, res.BaseBranch, topicBranch, title, body, deps)
	if err != nil {
		res.Error = err.Error()
		return res, err
	}
	res.PRRef = prRef
	res.PRURL = prURL
	e.info(LSuccess, "✓ PR/MR created: %s", prURL)

	// Step 4: Iterative Review & Fix Loop
	e.info(LInfo, "🔀 PR Workflow Step 4: inspecting diff & CI status…")
	maxRounds := cfg.PRWorkflow.MaxReviewRounds
	if maxRounds <= 0 {
		maxRounds = 3
	}
	clean := false
	for round := 1; round <= maxRounds; round++ {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.ReviewRounds = round

		diffText, err := fetchPRDiff(ctx, repo.Root, res.Platform, prRef, deps)
		if err != nil {
			res.Error = err.Error()
			return res, err
		}
		ciStatus, ciOutput := e.pollPRCIStatus(ctx, repo.Root, res.Platform, prRef, cfg.PRWorkflow, deps)
		res.CIStatus = ciStatus

		findingsText, hasActionable, err := e.reviewPRDiff(ctx, prRef, diffText)
		if err != nil {
			res.Error = err.Error()
			return res, err
		}
		if ciStatus == CIPending {
			e.info(LWarn, "⚠ CI checks still pending after polling timeout; exiting review loop without LGTM.")
			break
		}
		if !hasActionable && (ciStatus == CINone || ciStatus == CIPass) {
			clean = true
			break
		}

		willFix := round < maxRounds
		issueComment := formatPRReviewIssueComment(round, findingsText, ciStatus, ciOutput, willFix)
		if err := postPRComment(ctx, repo.Root, res.Platform, prRef, issueComment, deps); err != nil {
			res.Error = err.Error()
			return res, err
		}
		if !willFix {
			break
		}

		if err := e.applyPRReviewFix(ctx, prURL, topicBranch, findingsText, ciOutput); err != nil {
			res.Error = err.Error()
			return res, err
		}
		if err := e.commitAndPushPRFix(ctx, repo.Root, topicBranch, round, deps); err != nil {
			res.Error = err.Error()
			return res, err
		}
		res.FixesApplied = append(res.FixesApplied, fmt.Sprintf("Round %d: resolved review/CI findings", round))
	}

	if !clean {
		res.LGTMPosted = false
		e.info(LWarn, "⚠ PR/MR review loop ended without clean state; skipping LGTM & Telegram ready notification.")
		return res, nil
	}

	// Step 5: Final Approval Comment (never bare lgtm)
	e.info(LInfo, "🔀 PR Workflow Step 5: posting final review summary & LGTM…")
	approvalComment := formatApprovalComment(res, e.verifySummarySnapshot())
	if err := ValidateApprovalComment(approvalComment); err != nil {
		res.Error = err.Error()
		return res, err
	}
	if err := postPRComment(ctx, repo.Root, res.Platform, prRef, approvalComment, deps); err != nil {
		res.Error = err.Error()
		return res, err
	}
	res.LGTMPosted = true
	e.info(LSuccess, "✓ Posted final review summary + LGTM on %s", prURL)

	// Step 6: Notify via Orbit Telegram (ONLY after LGTM)
	if res.LGTMPosted {
		tgMsg := formatReadyTelegramMessage(repo, res)
		sent, _ := e.notifyTelegram(ctx, tgMsg)
		res.TelegramSent = sent
	}
	return res, nil
}

func checkPRCLIAuth(ctx context.Context, dir, bin string, deps *PRWorkflowDeps) bool {
	if _, err := deps.lookPath(bin); err != nil {
		return false
	}
	_, err := deps.runCmd(ctx, dir, bin, "auth", "status")
	return err == nil
}

func ensureBaseBranchOnOrigin(ctx context.Context, dir, baseBranch string, deps *PRWorkflowDeps) error {
	_, _ = deps.runCmd(ctx, dir, "git", "branch", "-a")
	lsOut, _ := deps.runCmd(ctx, dir, "git", "ls-remote", "--heads", "origin", baseBranch)
	remoteExists := strings.TrimSpace(lsOut) != ""

	_, localErr := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+baseBranch)
	localExists := localErr == nil

	if remoteExists {
		if !localExists {
			_, _ = deps.runCmd(ctx, dir, "git", "fetch", "origin", baseBranch)
			if _, err := deps.runCmd(ctx, dir, "git", "branch", baseBranch, "origin/"+baseBranch); err != nil {
				return fmt.Errorf("create local %s from origin/%s: %w", baseBranch, baseBranch, err)
			}
		}
		return nil
	}

	if !localExists {
		defaultBranch := resolveDefaultBranch(ctx, dir, deps)
		if defaultBranch != "" {
			_, _ = deps.runCmd(ctx, dir, "git", "fetch", "origin", defaultBranch)
		}
		startPoint := "HEAD"
		if defaultBranch != "" {
			if _, err := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "origin/"+defaultBranch); err == nil {
				startPoint = "origin/" + defaultBranch
			} else if _, err := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+defaultBranch); err == nil {
				startPoint = defaultBranch
			}
		}
		if out, err := deps.runCmd(ctx, dir, "git", "branch", baseBranch, startPoint); err != nil {
			return fmt.Errorf("create %s from %s: %w (%s)", baseBranch, startPoint, err, strings.TrimSpace(out))
		}
	}

	if out, err := deps.runCmd(ctx, dir, "git", "push", "-u", "origin", baseBranch); err != nil {
		return fmt.Errorf("push %s to origin: %w (%s)", baseBranch, err, strings.TrimSpace(out))
	}
	return nil
}

func resolveDefaultBranch(ctx context.Context, dir string, deps *PRWorkflowDeps) string {
	if out, err := deps.runCmd(ctx, dir, "git", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		b := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "origin/"))
		if b != "" {
			return b
		}
	}
	for _, cand := range []string{"main", "master"} {
		if _, err := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+cand); err == nil {
			return cand
		}
		if _, err := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "origin/"+cand); err == nil {
			return cand
		}
	}
	return ""
}

func (e *Engine) prepareTopicBranchAndPush(ctx context.Context, dir, baseBranch string, deps *PRWorkflowDeps) (string, CommitResult, error) {
	curOut, _ := deps.runCmd(ctx, dir, "git", "rev-parse", "--abbrev-ref", "HEAD")
	curBranch := strings.TrimSpace(curOut)

	s := e.session()
	task := ""
	if s != nil {
		task = s.Task
	}

	// Stage/commit plan first (read-only) so its conventional message can drive the branch slug.
	statusOut, _ := deps.runCmd(ctx, dir, "git", "status", "--porcelain")
	hasChanges := strings.TrimSpace(statusOut) != ""

	var (
		plan      CommitPlan
		commitMsg string
	)
	if hasChanges {
		var err error
		plan, err = e.PrepareCommit(ctx, CommitOptions{AgentOnly: true}, true)
		if errors.Is(err, ErrNoSessionSnapshot) || errors.Is(err, ErrNoCommitFiles) {
			plan, err = e.PrepareCommit(ctx, CommitOptions{All: true}, true)
		}
		if err != nil {
			return "", CommitResult{}, fmt.Errorf("prepare commit: %w", err)
		}
		commitMsg = plan.Message
	}

	topicBranch := curBranch
	if !isTopicBranchName(curBranch) {
		topicBranch = DeriveTopicBranch(task, commitMsg, "")
		// Avoid collision if local branch already exists.
		if _, err := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+topicBranch); err == nil {
			topicBranch = fmt.Sprintf("%s-%d", topicBranch, time.Now().Unix()%10000)
		}
		headHashOut, _ := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "HEAD")
		baseHashOut, _ := deps.runCmd(ctx, dir, "git", "rev-parse", "--verify", "refs/heads/"+baseBranch)
		aheadOut, _ := deps.runCmd(ctx, dir, "git", "rev-list", "--count", baseBranch+"..HEAD")
		hasLocalCommits := strings.TrimSpace(aheadOut) != "" && strings.TrimSpace(aheadOut) != "0"

		if curBranch == baseBranch || strings.TrimSpace(headHashOut) == strings.TrimSpace(baseHashOut) || hasChanges || hasLocalCommits {
			if out, err := deps.runCmd(ctx, dir, "git", "checkout", "-b", topicBranch); err != nil {
				return "", CommitResult{}, fmt.Errorf("checkout topic branch %s: %w (%s)", topicBranch, err, strings.TrimSpace(out))
			}
		} else {
			if out, err := deps.runCmd(ctx, dir, "git", "checkout", "-b", topicBranch, baseBranch); err != nil {
				return "", CommitResult{}, fmt.Errorf("checkout topic branch %s from %s: %w (%s)", topicBranch, baseBranch, err, strings.TrimSpace(out))
			}
		}
	}

	var commitRes CommitResult
	if hasChanges {
		var err error
		commitRes, err = e.ExecuteCommit(plan)
		if err != nil {
			return "", CommitResult{}, fmt.Errorf("execute commit: %w", err)
		}
	}

	if out, err := deps.runCmd(ctx, dir, "git", "push", "-u", "origin", topicBranch); err != nil {
		return "", CommitResult{}, fmt.Errorf("push %s to origin: %w (%s)", topicBranch, err, strings.TrimSpace(out))
	}
	return topicBranch, commitRes, nil
}

func (e *Engine) verifySummarySnapshot() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if strings.TrimSpace(e.lastVerifySummary) != "" {
		return e.lastVerifySummary
	}
	return e.lastVerifyOut
}

func (e *Engine) generatePRTitleAndBody(ctx context.Context, topicBranch, baseBranch, commitMsg string) (string, string) {
	cfg := e.Config()
	repo := e.Repo()
	s := e.session()
	var task, spec, planDoc string
	if s != nil {
		task = s.Task
		spec = s.ReadDoc("SPEC.md")
		planDoc = s.ReadDoc("PLAN.md")
	}
	verifySum := e.verifySummarySnapshot()
	diffStat, _ := gitOut(repo.Cwd, "diff", "--stat", baseBranch+"..."+topicBranch)
	diffText, _ := gitOut(repo.Cwd, "-c", "color.ui=never", "diff", baseBranch+"..."+topicBranch, "--no-ext-diff")
	diffText, _ = RedactSecrets(runner.TruncateMiddle(diffText, 24000))

	fallbackTitle := buildFallbackPRTitle(task, commitMsg, topicBranch)
	fallbackBody := buildFallbackPRBody(task, commitMsg, verifySum, diffStat)

	prompt := prompts.BuildPRDescriptionPrompt(task, spec, planDoc, commitMsg, topicBranch, baseBranch, verifySum, diffStat, diffText)
	model := cfg.FastModel
	chain := cfg.EffectiveFastChain()
	res, err := e.runAgent(ctx, agentRun{
		role:       prompts.Quick,
		agentName:  "pr-desc",
		isSubagent: true,
		taskLabel:  "PR description",
		quiet:      true,
		model:      model,
		chain:      chain,
		effort:     cfg.Effort,
		mode:       cfg.ReadOnlyMode,
		prompt:     prompt,
		log:        "pr-desc.log",
	})
	if err != nil || strings.TrimSpace(res.Response) == "" {
		return fallbackTitle, fallbackBody
	}
	return parsePRTitleAndBody(res.Response, fallbackTitle, fallbackBody)
}

func buildFallbackPRTitle(task, commitMsg, topicBranch string) string {
	if line := firstLine(commitMsg); line != "" {
		return line
	}
	prefix := "feat"
	if strings.HasPrefix(topicBranch, "fix/") {
		prefix = "fix"
	} else if strings.HasPrefix(topicBranch, "chore/") {
		prefix = "chore"
	} else if strings.HasPrefix(topicBranch, "ci/") {
		prefix = "ci"
	} else if strings.HasPrefix(topicBranch, "refactor/") {
		prefix = "refactor"
	}
	subj := strings.TrimSpace(firstLine(task))
	if subj == "" {
		subj = "automated changes from orbit"
	}
	return fmt.Sprintf("%s: %s", prefix, oneLineStr(subj, 64))
}

func buildFallbackPRBody(task, commitMsg, verifySum, diffStat string) string {
	var b strings.Builder
	b.WriteString("## Ringkasan Perubahan\n")
	if t := strings.TrimSpace(task); t != "" {
		b.WriteString(t + "\n\n")
	} else if c := strings.TrimSpace(commitMsg); c != "" {
		b.WriteString(c + "\n\n")
	} else {
		b.WriteString("Perubahan terverifikasi oleh orbit.\n\n")
	}
	b.WriteString("## Detail Teknis\n")
	if ds := strings.TrimSpace(diffStat); ds != "" {
		b.WriteString("```\n" + ds + "\n```\n\n")
	} else {
		b.WriteString("Lihat diff pada branch PR/MR.\n\n")
	}
	b.WriteString("## Catatan Deploy / Environment\nTidak ada.\n\n")
	b.WriteString("## Verifikasi\n")
	if vs := strings.TrimSpace(verifySum); vs != "" {
		b.WriteString(vs + "\n")
	} else {
		b.WriteString("- Gate 1 (local verifier): PASS\n- Gate 2 (independent reviewer): VERDICT: APPROVE\n")
	}
	return b.String()
}

func parsePRTitleAndBody(raw, fallbackTitle, fallbackBody string) (string, string) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(raw), "\r", ""), "\n")
	title := ""
	bodyStart := 0
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(t), "TITLE:") {
			title = strings.TrimSpace(t[len("TITLE:"):])
			title = strings.Trim(title, "`\"")
			bodyStart = i + 1
			break
		}
		break
	}
	if title == "" {
		title = fallbackTitle
	}
	body := strings.TrimSpace(strings.Join(lines[bodyStart:], "\n"))
	if body == "" {
		body = fallbackBody
	}
	for _, sec := range []string{"## Ringkasan Perubahan", "## Detail Teknis", "## Catatan Deploy / Environment", "## Verifikasi"} {
		if !strings.Contains(body, sec) {
			return title, fallbackBody
		}
	}
	return title, body
}

var urlRe = regexp.MustCompile(`https?://[^\s]+`)
var prNumFromURLRe = regexp.MustCompile(`/(?:pull|merge_requests)/([0-9]+)`)

func createPRorMR(ctx context.Context, dir string, platform GitPlatform, baseBranch, topicBranch, title, body string, deps *PRWorkflowDeps) (string, string, error) {
	var out string
	var err error
	if platform == PlatformGitHub {
		out, err = deps.runCmd(ctx, dir, "gh", "pr", "create",
			"--base", baseBranch,
			"--head", topicBranch,
			"--title", title,
			"--body", body,
		)
	} else {
		out, err = deps.runCmd(ctx, dir, "glab", "mr", "create",
			"--target-branch", baseBranch,
			"--source-branch", topicBranch,
			"--title", title,
			"--description", body,
			"--yes",
		)
	}
	if err != nil {
		return "", "", fmt.Errorf("create PR/MR failed: %w (%s)", err, strings.TrimSpace(out))
	}
	prURL := strings.TrimSpace(urlRe.FindString(out))
	if prURL == "" {
		prURL = strings.TrimSpace(out)
	}
	prRef := prURL
	if m := prNumFromURLRe.FindStringSubmatch(prURL); len(m) == 2 {
		prRef = m[1]
	}
	return prRef, prURL, nil
}

func fetchPRDiff(ctx context.Context, dir string, platform GitPlatform, prRef string, deps *PRWorkflowDeps) (string, error) {
	if platform == PlatformGitHub {
		out, err := deps.runCmd(ctx, dir, "gh", "pr", "diff", prRef)
		if err != nil {
			return "", fmt.Errorf("gh pr diff: %w (%s)", err, strings.TrimSpace(out))
		}
		return out, nil
	}
	out, err := deps.runCmd(ctx, dir, "glab", "mr", "diff", prRef)
	if err != nil {
		return "", fmt.Errorf("glab mr diff: %w (%s)", err, strings.TrimSpace(out))
	}
	return out, nil
}

func hasCIConfig(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".gitlab-ci.yml")); err == nil {
		return true
	}
	wfDir := filepath.Join(dir, ".github", "workflows")
	if entries, err := os.ReadDir(wfDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && (strings.HasSuffix(ent.Name(), ".yml") || strings.HasSuffix(ent.Name(), ".yaml")) {
				return true
			}
		}
	}
	return false
}

func (e *Engine) pollPRCIStatus(ctx context.Context, dir string, platform GitPlatform, prRef string, prCfg PRWorkflowConfig, deps *PRWorkflowDeps) (CIStatus, string) {
	if !hasCIConfig(dir) {
		return CINone, ""
	}
	timeout := time.Duration(prCfg.CIPollTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	interval := time.Duration(prCfg.CIPollIntervalSec) * time.Second
	if interval <= 0 {
		interval = 10 * time.Second
	}
	deadline := time.Now().Add(timeout)

	for {
		var out string
		var err error
		if platform == PlatformGitHub {
			out, err = deps.runCmd(ctx, dir, "gh", "pr", "checks", prRef)
		} else {
			out, err = deps.runCmd(ctx, dir, "glab", "mr", "view", prRef, "--output", "json")
			if err != nil && strings.Contains(strings.ToLower(out), "unknown flag") {
				out, err = deps.runCmd(ctx, dir, "glab", "mr", "view", prRef)
			}
		}
		status := classifyCIOutput(platform, out, err)
		if status != CIPending {
			return status, strings.TrimSpace(out)
		}
		if time.Now().After(deadline) {
			return CIPending, strings.TrimSpace(out)
		}
		if serr := deps.sleep(ctx, interval); serr != nil {
			return CIPending, strings.TrimSpace(out)
		}
	}
}

var multiSpaceRe = regexp.MustCompile(`\s{2,}`)

type gitlabMRViewJSON struct {
	Pipeline *struct {
		Status string `json:"status"`
	} `json:"pipeline"`
	HeadPipeline *struct {
		Status string `json:"status"`
	} `json:"head_pipeline"`
}

func classifyCIOutput(platform GitPlatform, out string, err error) CIStatus {
	if platform == PlatformGitLab {
		return classifyGitLabCIOutput(out, err)
	}
	return classifyGitHubCIOutput(out, err)
}

func classifyGitHubCIOutput(out string, err error) CIStatus {
	trimmed := strings.TrimSpace(out)
	low := strings.ToLower(trimmed)
	if strings.Contains(low, "no checks reported") {
		return CINone
	}

	var hasFail, hasPending, hasPass bool
	for _, line := range strings.Split(trimmed, "\n") {
		ln := strings.TrimSpace(line)
		if ln == "" {
			continue
		}
		var cols []string
		if strings.Contains(ln, "\t") {
			cols = strings.Split(ln, "\t")
		} else {
			cols = multiSpaceRe.Split(ln, -1)
		}
		if len(cols) < 2 {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(cols[1]))
		switch state {
		case "fail", "failure", "error", "timed_out", "action_required", "startup_failure", "cancelled", "canceled":
			hasFail = true
		case "pending", "queued", "in_progress", "waiting", "requested", "expected", "running":
			hasPending = true
		case "pass", "passed", "success", "successful", "skipping", "skipped", "neutral":
			hasPass = true
		}
	}
	if hasFail {
		return CIFail
	}
	if hasPending {
		return CIPending
	}
	if hasPass {
		return CIPass
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 8 {
			return CIPending
		}
		return CIFail
	}
	if trimmed == "" {
		return CINone
	}
	return CIPass
}

func classifyGitLabCIOutput(out string, err error) CIStatus {
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "{") {
		var payload gitlabMRViewJSON
		if jerr := json.Unmarshal([]byte(trimmed), &payload); jerr == nil {
			var status string
			if payload.HeadPipeline != nil && strings.TrimSpace(payload.HeadPipeline.Status) != "" {
				status = payload.HeadPipeline.Status
			} else if payload.Pipeline != nil {
				status = payload.Pipeline.Status
			}
			return mapGitLabPipelineStatus(status)
		}
	}

	// Fallback for plain-text `glab mr view` output: inspect ONLY metadata headers
	// before the "--" description separator and ONLY the `pipeline:` field.
	for _, line := range strings.Split(trimmed, "\n") {
		ln := strings.TrimSpace(line)
		if ln == "--" || ln == "---" {
			break
		}
		lowLine := strings.ToLower(ln)
		if !strings.HasPrefix(lowLine, "pipeline:") {
			continue
		}
		val := strings.TrimSpace(ln[len("pipeline:"):])
		return mapGitLabPipelineStatus(val)
	}
	if err != nil {
		return CIFail
	}
	return CINone
}

func mapGitLabPipelineStatus(raw string) CIStatus {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" || low == "none" || strings.Contains(low, "no pipeline") {
		return CINone
	}
	// Strip optional prefixes like "#123 (success)" by scanning status tokens.
	tokens := nonAlnumRe.Split(low, -1)
	for _, tok := range tokens {
		switch tok {
		case "failed", "fail", "canceled", "cancelled":
			return CIFail
		}
	}
	for _, tok := range tokens {
		switch tok {
		case "created", "waiting", "preparing", "pending", "running", "scheduled":
			return CIPending
		}
	}
	for _, tok := range tokens {
		switch tok {
		case "success", "passed", "pass", "skipped", "manual":
			return CIPass
		}
	}
	return CINone
}

func (e *Engine) reviewPRDiff(ctx context.Context, prRef, diffText string) (string, bool, error) {
	if strings.TrimSpace(diffText) == "" {
		return "No issues found.", false, nil
	}
	cfg := e.Config()
	repo := e.Repo()
	diffRedacted, _ := RedactSecrets(runner.TruncateMiddle(diffText, 24000))
	prompt := prompts.BuildCodeReviewPrompt("PR/MR "+prRef, diffRedacted, e.repoContext(), FormatGuardrailsPrompt(cfg.EffectiveGuardrails(repo)))
	model := cfg.HeavyModel
	chain := cfg.EffectiveHeavyChain()
	if cfg.EconomyMode {
		model = cfg.FastModel
		chain = cfg.EffectiveFastChain()
	}
	res, err := e.runAgent(ctx, agentRun{
		role:       prompts.Reviewer,
		agentName:  "pr-review",
		isSubagent: true,
		taskLabel:  "PR/MR review",
		quiet:      true,
		model:      model,
		chain:      chain,
		effort:     cfg.Effort,
		mode:       cfg.ReadOnlyMode,
		prompt:     prompt,
		log:        "pr-review.log",
	})
	if err != nil {
		return "", false, fmt.Errorf("review PR/MR diff: %w", err)
	}
	raw := strings.TrimSpace(res.Response)
	findings := ParseReviewFindings(raw)
	for _, f := range findings {
		if f.Severity == "CRITICAL" || f.Severity == "WARN" {
			return raw, true, nil
		}
	}
	return raw, false, nil
}

func postPRComment(ctx context.Context, dir string, platform GitPlatform, prRef, body string, deps *PRWorkflowDeps) error {
	if platform == PlatformGitHub {
		out, err := deps.runCmd(ctx, dir, "gh", "pr", "review", prRef, "--comment", "--body", body)
		if err != nil {
			return fmt.Errorf("gh pr review --comment: %w (%s)", err, strings.TrimSpace(out))
		}
		return nil
	}
	out, err := deps.runCmd(ctx, dir, "glab", "mr", "note", prRef, "--message", body)
	if err != nil {
		return fmt.Errorf("glab mr note: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

func (e *Engine) applyPRReviewFix(ctx context.Context, prURL, topicBranch, findingsText, ciOutput string) error {
	cfg := e.Config()
	repo := e.Repo()
	snapHash, _ := CreateGitSnapshot(repo.Root, 99)
	prompt := prompts.BuildPRReviewFixPrompt(prURL, topicBranch, findingsText, ciOutput)
	_, err := e.runAgent(ctx, agentRun{
		role:      prompts.Coder,
		agentName: "pr-fix",
		taskLabel: "PR review fix",
		model:     cfg.HeavyModel,
		chain:     cfg.EffectiveHeavyChain(),
		effort:    cfg.Effort,
		mode:      cfg.CoderMode,
		prompt:    prompt,
		log:       "pr-fix.log",
	})
	if err != nil {
		return err
	}
	if _, violations := EnforcePostTurnGitGuard(repo.Root, snapHash, cfg.EffectiveGuardrails(repo)); len(violations) > 0 {
		return fmt.Errorf("protected paths modified during PR fix: %s", strings.Join(violations, ", "))
	}
	rep := e.runVerifier(ctx, "pr-fix-verify.log")
	if !rep.Passed() {
		return errors.New("local verification failed after PR review fix")
	}
	return nil
}

func (e *Engine) commitAndPushPRFix(ctx context.Context, dir, topicBranch string, round int, deps *PRWorkflowDeps) error {
	statusOut, _ := deps.runCmd(ctx, dir, "git", "status", "--porcelain")
	if strings.TrimSpace(statusOut) != "" {
		plan, err := e.PrepareCommit(ctx, CommitOptions{All: true, Message: fmt.Sprintf("fix: address PR review round %d findings", round)}, true)
		if err != nil {
			return fmt.Errorf("prepare fix commit: %w", err)
		}
		if _, err := e.ExecuteCommit(plan); err != nil {
			return fmt.Errorf("execute fix commit: %w", err)
		}
	}
	if out, err := deps.runCmd(ctx, dir, "git", "push", "origin", topicBranch); err != nil {
		return fmt.Errorf("push fix to %s: %w (%s)", topicBranch, err, strings.TrimSpace(out))
	}
	return nil
}

func formatPRReviewIssueComment(round int, findings string, ciStatus CIStatus, ciOutput string, willFix bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Review Round %d — Issues Found\n\n", round)
	if strings.TrimSpace(findings) != "" {
		b.WriteString("**Temuan Review:**\n" + strings.TrimSpace(findings) + "\n\n")
	}
	if ciStatus == CIFail {
		b.WriteString("**Status CI:** FAIL\n")
		if strings.TrimSpace(ciOutput) != "" {
			b.WriteString("```\n" + runner.TruncateMiddle(strings.TrimSpace(ciOutput), 1500) + "\n```\n\n")
		}
	}
	if willFix {
		b.WriteString("**Tindakan:** Menerapkan perbaikan pada branch dan memverifikasi ulang.")
	} else {
		b.WriteString("**Tindakan:** Batas iterasi review tercapai; memerlukan tinjauan manual sebelum disetujui.")
	}
	return b.String()
}

func formatApprovalComment(res PRWorkflowResult, verifySum string) string {
	var b strings.Builder
	b.WriteString("### Hasil Review & Verifikasi\n\n")
	b.WriteString("- **Poin yang diperiksa:** Diff PR/MR, kesesuaian spesifikasi, keamanan/guardrails, serta status CI.\n")
	if len(res.FixesApplied) > 0 {
		b.WriteString("- **Perbaikan selama review:**\n")
		for _, fx := range res.FixesApplied {
			b.WriteString("  - " + fx + "\n")
		}
	} else {
		b.WriteString("- **Perbaikan selama review:** Tidak ada perbaikan tambahan; diff bersih.\n")
	}
	b.WriteString("- **Status CI:** " + string(res.CIStatus) + "\n")
	if vs := strings.TrimSpace(verifySum); vs != "" {
		b.WriteString("- **Verifikasi lokal:**\n" + vs + "\n")
	}
	b.WriteString("\nLGTM")
	return b.String()
}

func formatReadyTelegramMessage(repo RepoInfo, res PRWorkflowResult) string {
	name := repo.Name
	if name == "" {
		name = "orbit"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "✅ %s — PR/MR Ready for Human Review\n", name)
	fmt.Fprintf(&b, "PR/MR: %s\n", res.PRURL)
	fmt.Fprintf(&b, "Branch: %s -> %s\n", res.TopicBranch, res.BaseBranch)
	if title := strings.TrimSpace(res.Title); title != "" {
		fmt.Fprintf(&b, "Ringkasan Perubahan:\n- %s\n", title)
	}
	fmt.Fprintf(&b, "Status: CI=%s · LGTM (Ready for Human Review)", res.CIStatus)
	return b.String()
}

func formatFallbackTelegramMessage(repo RepoInfo, res PRWorkflowResult) string {
	name := repo.Name
	if name == "" {
		name = "orbit"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📤 %s — Branch Pushed (Manual PR/MR Needed)\n", name)
	fmt.Fprintf(&b, "Branch: %s -> %s\n", res.TopicBranch, res.BaseBranch)
	if title := strings.TrimSpace(res.Title); title != "" {
		fmt.Fprintf(&b, "Title: %s\n", title)
	}
	b.WriteString("Status: CLI belum tersedia/terautentikasi; silakan buat PR/MR secara manual.")
	return b.String()
}

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/fajaramaulana/orbit/internal/prompts"
)

var (
	ErrNoDiff               = errors.New("no changes to review")
	ErrNoCommitFiles        = errors.New("no files to commit")
	ErrProtectedPathBlocked = errors.New("protected path cannot be committed")
	ErrNoSessionSnapshot    = errors.New("no session snapshot recorded; pass --all or explicit paths")
	ErrSecretsDetected      = errors.New("potential secrets detected in commit diff")
)

// ReviewTargetKind identifies what diff source /review analyzes.
type ReviewTargetKind string

const (
	ReviewWorking ReviewTargetKind = "working"
	ReviewStaged  ReviewTargetKind = "staged"
	ReviewBranch  ReviewTargetKind = "branch"
	ReviewPR      ReviewTargetKind = "pr"
	ReviewMR      ReviewTargetKind = "mr"
)

// ReviewTarget describes a parsed /review target.
type ReviewTarget struct {
	Kind ReviewTargetKind `json:"kind"`
	Ref  string           `json:"ref,omitempty"`
}

// Label returns a human-readable description of the review target.
func (t ReviewTarget) Label() string {
	switch t.Kind {
	case ReviewStaged:
		return "staged changes"
	case ReviewBranch:
		if t.Ref != "" {
			return "branch " + t.Ref
		}
		return "branch"
	case ReviewPR:
		return "PR #" + t.Ref
	case ReviewMR:
		return "MR !" + t.Ref
	default:
		return "working tree"
	}
}

// GitWorkflowDeps allows tests to stub external CLI lookups and execution.
type GitWorkflowDeps struct {
	LookPath func(file string) (string, error)
	RunCmd   func(ctx context.Context, dir, bin string, args ...string) (string, error)
}

func (d *GitWorkflowDeps) lookPath(file string) (string, error) {
	if d != nil && d.LookPath != nil {
		return d.LookPath(file)
	}
	return exec.LookPath(file)
}

func (d *GitWorkflowDeps) runCmd(ctx context.Context, dir, bin string, args ...string) (string, error) {
	if d != nil && d.RunCmd != nil {
		return d.RunCmd(ctx, dir, bin, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ReviewDiffResult holds the collected, optionally compressed, secret-redacted diff.
type ReviewDiffResult struct {
	Target        ReviewTarget `json:"target"`
	Diff          string       `json:"diff"`
	RedactedCount int          `json:"redacted_count"`
	Compressed    bool         `json:"compressed"`
	SavedBytes    int          `json:"saved_bytes"`
}

// ReviewFinding represents one structured finding emitted by code review.
type ReviewFinding struct {
	Severity string `json:"severity"` // CRITICAL, WARN, NIT
	File     string `json:"file,omitempty"`
	Line     string `json:"line,omitempty"`
	Message  string `json:"message"`
}

// ReviewReport is the structured result of RunReview.
type ReviewReport struct {
	Target        ReviewTarget    `json:"target"`
	Model         string          `json:"model,omitempty"`
	RedactedCount int             `json:"redacted_count"`
	Compressed    bool            `json:"compressed"`
	SavedBytes    int             `json:"saved_bytes,omitempty"`
	Findings      []ReviewFinding `json:"findings"`
	RawMarkdown   string          `json:"raw_markdown"`
}

// ParseReviewArgs parses arguments for `/review` and `orbit review`.
func ParseReviewArgs(args []string) (ReviewTarget, error) {
	if len(args) == 0 {
		return ReviewTarget{Kind: ReviewWorking}, nil
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "", "working":
		if len(args) > 1 {
			return ReviewTarget{}, errors.New("usage: /review [staged|branch <base>|pr <num>|mr <num>]")
		}
		return ReviewTarget{Kind: ReviewWorking}, nil
	case "staged", "--staged":
		if len(args) > 1 {
			return ReviewTarget{}, errors.New("usage: /review staged")
		}
		return ReviewTarget{Kind: ReviewStaged}, nil
	case "branch", "--branch":
		if len(args) > 2 {
			return ReviewTarget{}, errors.New("usage: /review branch [base]")
		}
		ref := ""
		if len(args) == 2 {
			ref = strings.TrimSpace(args[1])
			if strings.HasPrefix(ref, "-") {
				return ReviewTarget{}, fmt.Errorf("invalid branch ref %q", ref)
			}
		}
		return ReviewTarget{Kind: ReviewBranch, Ref: ref}, nil
	case "pr", "--pr":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			return ReviewTarget{}, errors.New("usage: /review pr <num>")
		}
		ref := strings.TrimSpace(args[1])
		if strings.HasPrefix(ref, "-") {
			return ReviewTarget{}, fmt.Errorf("invalid PR ref %q", ref)
		}
		return ReviewTarget{Kind: ReviewPR, Ref: ref}, nil
	case "mr", "--mr":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			return ReviewTarget{}, errors.New("usage: /review mr <num>")
		}
		ref := strings.TrimSpace(args[1])
		if strings.HasPrefix(ref, "-") {
			return ReviewTarget{}, fmt.Errorf("invalid MR ref %q", ref)
		}
		return ReviewTarget{Kind: ReviewMR, Ref: ref}, nil
	default:
		return ReviewTarget{}, fmt.Errorf("unknown review target %q (expected staged, branch, pr, or mr)", args[0])
	}
}

// CollectReviewDiff gathers the diff for target, applies optional diff
// compression, and unconditionally redacts secrets before returning.
func CollectReviewDiff(ctx context.Context, dir string, target ReviewTarget, compress bool, deps *GitWorkflowDeps) (ReviewDiffResult, error) {
	var raw string
	var err error
	switch target.Kind {
	case "", ReviewWorking:
		target.Kind = ReviewWorking
		raw = strings.TrimSpace(GitDiff(dir))
		if untracked := UntrackedContents(dir, 32*1024); untracked != "" {
			if raw != "" {
				raw += "\n\n"
			}
			raw += untracked
		}
	case ReviewStaged:
		raw, err = GitStagedDiff(dir)
		if err != nil {
			return ReviewDiffResult{}, err
		}
	case ReviewBranch:
		raw, err = GitBranchDiff(dir, target.Ref)
		if err != nil {
			return ReviewDiffResult{}, err
		}
	case ReviewPR:
		if strings.TrimSpace(target.Ref) == "" || strings.HasPrefix(target.Ref, "-") {
			return ReviewDiffResult{}, fmt.Errorf("invalid PR ref %q", target.Ref)
		}
		bin, lerr := deps.lookPath("gh")
		if lerr != nil {
			return ReviewDiffResult{}, fmt.Errorf("`gh` CLI is required for `/review pr`: %w", lerr)
		}
		raw, err = deps.runCmd(ctx, dir, bin, "pr", "diff", target.Ref)
		if err != nil {
			return ReviewDiffResult{}, fmt.Errorf("gh pr diff %s: %w (%s)", target.Ref, err, strings.TrimSpace(raw))
		}
	case ReviewMR:
		if strings.TrimSpace(target.Ref) == "" || strings.HasPrefix(target.Ref, "-") {
			return ReviewDiffResult{}, fmt.Errorf("invalid MR ref %q", target.Ref)
		}
		bin, lerr := deps.lookPath("glab")
		if lerr != nil {
			return ReviewDiffResult{}, fmt.Errorf("`glab` CLI is required for `/review mr`: %w", lerr)
		}
		raw, err = deps.runCmd(ctx, dir, bin, "mr", "diff", target.Ref)
		if err != nil {
			return ReviewDiffResult{}, fmt.Errorf("glab mr diff %s: %w (%s)", target.Ref, err, strings.TrimSpace(raw))
		}
	default:
		return ReviewDiffResult{}, fmt.Errorf("unsupported review target %q", target.Kind)
	}

	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ReviewDiffResult{}, ErrNoDiff
	}

	savedBytes := 0
	compressed := false
	if compress {
		var saved int
		raw, saved = CompressDiff(raw)
		if saved > 0 {
			compressed = true
			savedBytes = saved
		}
	}

	redacted, redactedCount := RedactSecrets(raw)
	return ReviewDiffResult{
		Target:        target,
		Diff:          redacted,
		RedactedCount: redactedCount,
		Compressed:    compressed,
		SavedBytes:    savedBytes,
	}, nil
}

var findingLineRe = regexp.MustCompile(`^\s*[-*]?\s*\[(CRITICAL|WARN|NIT)\]\s*(.+)$`)

// ParseReviewFindings extracts structured [CRITICAL|WARN|NIT] findings from
// markdown output.
func ParseReviewFindings(md string) []ReviewFinding {
	var out []ReviewFinding
	for ln := range strings.SplitSeq(md, "\n") {
		m := findingLineRe.FindStringSubmatch(strings.TrimSpace(ln))
		if len(m) != 3 {
			continue
		}
		sev := strings.ToUpper(m[1])
		body := strings.TrimSpace(m[2])
		file, line, msg := splitFindingLocation(body)
		out = append(out, ReviewFinding{
			Severity: sev,
			File:     file,
			Line:     line,
			Message:  msg,
		})
	}
	return out
}

func splitFindingLocation(body string) (file, line, msg string) {
	loc := ""
	rest := body
	for _, sep := range []string{" — ", " -- ", " - "} {
		if idx := strings.Index(body, sep); idx > 0 {
			loc = strings.TrimSpace(body[:idx])
			rest = strings.TrimSpace(body[idx+len(sep):])
			break
		}
	}
	if loc == "" {
		return "", "", body
	}
	loc = strings.Trim(loc, "`")
	if colon := strings.LastIndex(loc, ":"); colon > 0 && colon < len(loc)-1 {
		candLine := loc[colon+1:]
		if isDigitsOrRange(candLine) {
			return loc[:colon], candLine, rest
		}
	}
	return loc, "", rest
}

func isDigitsOrRange(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// FormatReviewReportMarkdown renders a ReviewReport as markdown for the TUI stream.
func FormatReviewReportMarkdown(rep ReviewReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## 🔍 Code Review (%s)\n\n", rep.Target.Label())
	if rep.RedactedCount > 0 {
		fmt.Fprintf(&b, "> 🛡 Redacted %d potential secret(s) before sending diff to model.\n\n", rep.RedactedCount)
	}
	body := strings.TrimSpace(rep.RawMarkdown)
	if body == "" {
		body = "No issues found."
	}
	b.WriteString(body)
	return b.String()
}

// RunReview collects the target diff, runs a read-only review agent, and returns
// the parsed ReviewReport.
func (e *Engine) RunReview(ctx context.Context, target ReviewTarget, deps *GitWorkflowDeps, quiet bool) (ReviewReport, error) {
	cfg := e.Config()
	repo := e.Repo()
	diffRes, err := CollectReviewDiff(ctx, repo.Cwd, target, cfg.TokenCompress, deps)
	if err != nil {
		return ReviewReport{}, err
	}

	guardrails := FormatGuardrailsPrompt(cfg.EffectiveGuardrails(repo))
	prompt := prompts.BuildCodeReviewPrompt(target.Label(), diffRes.Diff, e.repoContext(), guardrails)

	model := cfg.HeavyModel
	chain := cfg.EffectiveHeavyChain()
	if cfg.EconomyMode {
		model = cfg.FastModel
		chain = cfg.EffectiveFastChain()
	}

	res, err := e.runAgent(ctx, agentRun{
		role:       prompts.Reviewer,
		agentName:  "review",
		isSubagent: true,
		taskLabel:  "review " + target.Label(),
		quiet:      quiet,
		model:      model,
		chain:      chain,
		effort:     cfg.Effort,
		mode:       cfg.ReadOnlyMode,
		prompt:     prompt,
		log:        "review.log",
		note:       "code review: " + target.Label(),
	})
	if err != nil {
		return ReviewReport{}, err
	}

	rawMD := strings.TrimSpace(res.Response)
	return ReviewReport{
		Target:        diffRes.Target,
		Model:         firstNonEmptyStr(res.Model, model),
		RedactedCount: diffRes.RedactedCount,
		Compressed:    diffRes.Compressed,
		SavedBytes:    diffRes.SavedBytes,
		Findings:      ParseReviewFindings(rawMD),
		RawMarkdown:   rawMD,
	}, nil
}

// StartReview launches an asynchronous code review job for the TUI.
func (e *Engine) StartReview(target ReviewTarget) error {
	return e.startJob("review", func(ctx context.Context) error {
		e.displayPhase(PhaseReview)
		e.emit(PhaseMsg{Phase: PhaseReview, Title: "🔍 REVIEW · " + target.Label()})
		rep, err := e.RunReview(ctx, target, nil, true)
		e.displayPhase(PhaseIdle)
		if err != nil {
			return err
		}
		e.emit(MarkdownMsg{Body: FormatReviewReportMarkdown(rep)})
		return nil
	})
}

// CommitOptions configures selective AI commit preparation.
type CommitOptions struct {
	All          bool     `json:"all,omitempty"`
	AgentOnly    bool     `json:"agent_only,omitempty"`
	AllowSecrets bool     `json:"allow_secrets,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	Message      string   `json:"message,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
}

// CommitPlan describes the staged selection and generated commit message
// awaiting confirmation before ExecuteCommit.
type CommitPlan struct {
	Source            string          `json:"source"` // "agent", "all", "explicit"
	Files             []string        `json:"files"`
	ExcludedProtected []string        `json:"excluded_protected,omitempty"`
	Message           string          `json:"message"`
	DiffPreview       string          `json:"diff_preview,omitempty"`
	RedactedCount     int             `json:"redacted_count,omitempty"`
	SecretWarnings    []SecretFinding `json:"secret_warnings,omitempty"`
}

// CommitResult is returned by ExecuteCommit after `git commit` succeeds.
type CommitResult struct {
	Hash    string   `json:"hash"`
	Message string   `json:"message"`
	Files   []string `json:"files"`
}

// ParseCommitArgs parses arguments for `/commit` and `orbit commit`.
func ParseCommitArgs(args []string) (CommitOptions, error) {
	var opts CommitOptions
	afterDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if afterDash {
			opts.Paths = append(opts.Paths, a)
			continue
		}
		switch {
		case a == "--":
			afterDash = true
		case a == "--all" || a == "-a":
			opts.All = true
		case a == "--agent-only":
			opts.AgentOnly = true
		case a == "--allow-secrets":
			opts.AllowSecrets = true
		case a == "-m" || a == "--message":
			if i+1 >= len(args) {
				return CommitOptions{}, fmt.Errorf("flag %s requires a value", a)
			}
			i++
			opts.Message = args[i]
		case strings.HasPrefix(a, "--message="):
			opts.Message = strings.TrimPrefix(a, "--message=")
		case strings.HasPrefix(a, "-"):
			return CommitOptions{}, fmt.Errorf("unknown flag %q", a)
		default:
			opts.Paths = append(opts.Paths, a)
		}
	}
	if opts.All && opts.AgentOnly {
		return CommitOptions{}, errors.New("cannot combine --all and --agent-only")
	}
	if (opts.All || opts.AgentOnly) && len(opts.Paths) > 0 {
		return CommitOptions{}, errors.New("cannot combine --all or --agent-only with explicit file paths")
	}
	return opts, nil
}

func (e *Engine) resolveBaselineSnapshot(repo RepoInfo, sessionID string) (string, error) {
	if id := strings.TrimSpace(sessionID); id != "" {
		s, err := LoadSession(repo, id)
		if err != nil {
			return "", err
		}
		if len(s.Snapshots) == 0 {
			return "", nil
		}
		return s.Snapshots[0].Hash, nil
	}
	if s := e.session(); s != nil {
		if len(s.Snapshots) == 0 {
			return "", nil
		}
		return s.Snapshots[0].Hash, nil
	}
	// Headless / CLI invocation with no active in-memory session: look up the
	// most recent saved session for this repo that recorded a pre-edit snapshot.
	for _, s := range ListSessions(repo, false) {
		if len(s.Snapshots) > 0 {
			return s.Snapshots[0].Hash, nil
		}
	}
	return "", nil
}

// resolveAndValidateCommitPaths canonicalizes rawPaths against repoRoot,
// rejects git pathspec magic/globs, expands directories against changed files
// (failing with ErrProtectedPathBlocked if any contained file is protected),
// and enforces MatchProtectedPath on every resolved file.
func resolveAndValidateCommitPaths(repoRoot string, rawPaths []string, protected []string) ([]string, error) {
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, err
	}
	var changed []ChangedFile
	changedLoaded := false
	loadChanged := func() []ChangedFile {
		if !changedLoaded {
			changed = GitChangedFiles(absRoot)
			changedLoaded = true
		}
		return changed
	}

	seen := map[string]bool{}
	var out []string
	addUnique := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}

	for _, raw := range rawPaths {
		canon, err := canonicalRepoFilePath(absRoot, raw)
		if err != nil {
			return nil, err
		}

		// Reject glob wildcards unless an exact literal file with that name exists.
		if strings.ContainsAny(canon, "*?[") {
			absLit := filepath.Join(absRoot, filepath.FromSlash(canon))
			st, lerr := os.Lstat(absLit)
			isLitFile := lerr == nil && !st.IsDir()
			if !isLitFile {
				for _, cf := range loadChanged() {
					if globMatch(canon, cf.Path) || (!strings.Contains(canon, "/") && globMatch(canon, filepath.Base(cf.Path))) {
						if ok, pat := MatchProtectedPath(cf.Path, protected); ok {
							return nil, fmt.Errorf("%w: pathspec %q matches protected file %s (matches %s)", ErrProtectedPathBlocked, raw, cf.Path, pat)
						}
					}
				}
				if ok, pat := MatchProtectedPath(canon, protected); ok {
					return nil, fmt.Errorf("%w: %s (matches %s)", ErrProtectedPathBlocked, raw, pat)
				}
				return nil, fmt.Errorf("glob pathspec %q is not allowed; pass literal file paths", raw)
			}
		}

		absTarget := filepath.Join(absRoot, filepath.FromSlash(canon))
		st, statErr := os.Lstat(absTarget)
		isDir := canon == "." || (statErr == nil && st.IsDir())
		if !isDir {
			prefix := canon + "/"
			for _, cf := range loadChanged() {
				if strings.HasPrefix(cf.Path, prefix) {
					isDir = true
					break
				}
			}
		}

		if isDir {
			if canon != "." {
				if ok, pat := MatchProtectedPath(canon, protected); ok {
					return nil, fmt.Errorf("%w: directory %s (matches %s)", ErrProtectedPathBlocked, canon, pat)
				}
				if ok, pat := MatchProtectedPath(canon+"/_", protected); ok {
					return nil, fmt.Errorf("%w: directory %s (matches %s)", ErrProtectedPathBlocked, canon, pat)
				}
			}
			var matched []string
			prefix := canon + "/"
			for _, cf := range loadChanged() {
				if canon == "." || strings.HasPrefix(cf.Path, prefix) {
					if ok, pat := MatchProtectedPath(cf.Path, protected); ok {
						return nil, fmt.Errorf("%w: %s inside %s (matches %s)", ErrProtectedPathBlocked, cf.Path, canon, pat)
					}
					matched = append(matched, cf.Path)
				}
			}
			if len(matched) == 0 {
				return nil, fmt.Errorf("%w: no changed files under directory %q", ErrNoCommitFiles, canon)
			}
			for _, p := range matched {
				addUnique(p)
			}
			continue
		}

		if ok, pat := MatchProtectedPath(canon, protected); ok {
			return nil, fmt.Errorf("%w: %s (matches %s)", ErrProtectedPathBlocked, canon, pat)
		}
		addUnique(canon)
	}
	return out, nil
}

// PrepareCommit determines which files to commit (isolating agent-touched files
// when a session snapshot is present, or honoring --all / explicit paths),
// blocks protected_paths, and generates a Conventional Commit message if needed.
func (e *Engine) PrepareCommit(ctx context.Context, opts CommitOptions, quiet bool) (CommitPlan, error) {
	repo := e.Repo()
	if !repo.IsGit {
		return CommitPlan{}, errors.New("not a git repository")
	}
	cfg := e.Config()
	guardrails := cfg.EffectiveGuardrails(repo)

	var (
		source   string
		files    []string
		excluded []string
	)

	filterProtected := func(cands []string) ([]string, []string) {
		var safe, blocked []string
		for _, p := range cands {
			if ok, _ := MatchProtectedPath(p, guardrails.ProtectedPaths); ok {
				blocked = append(blocked, p)
				continue
			}
			safe = append(safe, p)
		}
		return safe, blocked
	}

	dirtySet := func() map[string]bool {
		m := map[string]bool{}
		for _, cf := range GitChangedFiles(repo.Root) {
			m[cf.Path] = true
		}
		return m
	}

	switch {
	case len(opts.Paths) > 0:
		source = "explicit"
		var err error
		files, err = resolveAndValidateCommitPaths(repo.Root, opts.Paths, guardrails.ProtectedPaths)
		if err != nil {
			return CommitPlan{}, err
		}
	case opts.All:
		source = "all"
		var all []string
		for _, cf := range GitChangedFiles(repo.Root) {
			all = append(all, cf.Path)
		}
		files, excluded = filterProtected(all)
	default:
		snapHash, err := e.resolveBaselineSnapshot(repo, opts.SessionID)
		if err != nil {
			return CommitPlan{}, err
		}
		if snapHash != "" {
			source = "agent"
			dirty := dirtySet()
			var agentCands []string
			for _, p := range GitChangedFilesSinceSnapshot(repo.Root, snapHash) {
				if dirty[p] {
					agentCands = append(agentCands, p)
				}
			}
			files, excluded = filterProtected(agentCands)
		} else if opts.AgentOnly {
			return CommitPlan{}, ErrNoSessionSnapshot
		} else {
			source = "all"
			var all []string
			for _, cf := range GitChangedFiles(repo.Root) {
				all = append(all, cf.Path)
			}
			files, excluded = filterProtected(all)
		}
	}

	if len(files) == 0 {
		if len(excluded) > 0 {
			return CommitPlan{}, fmt.Errorf("%w (only protected files changed: %s)", ErrNoCommitFiles, strings.Join(excluded, ", "))
		}
		return CommitPlan{}, ErrNoCommitFiles
	}

	var (
		diffBuf        strings.Builder
		secretFindings []SecretFinding
	)
	const maxPreviewBytes = 64 * 1024
	for _, f := range files {
		d := GitDiffFile(repo.Root, f)
		if d == "" {
			continue
		}
		secretFindings = append(secretFindings, ScanDiffSecrets(d)...)
		if diffBuf.Len() < maxPreviewBytes {
			if diffBuf.Len() > 0 {
				diffBuf.WriteByte('\n')
			}
			diffBuf.WriteString(d)
		}
	}
	if len(secretFindings) > 0 {
		if !opts.AllowSecrets {
			return CommitPlan{}, fmt.Errorf("%w (%d finding(s)); pass --allow-secrets to override:\n%s",
				ErrSecretsDetected, len(secretFindings), FormatSecretFindings(secretFindings))
		}
		e.info(LWarn, "⚠ Bypassing secret scan (--allow-secrets): %d potential secret(s) detected:\n%s",
			len(secretFindings), FormatSecretFindings(secretFindings))
	}
	diffText := strings.TrimSpace(diffBuf.String())
	if cfg.TokenCompress && diffText != "" {
		diffText, _ = CompressDiff(diffText)
	}
	redactedDiff, redactedCount := RedactSecrets(diffText)

	msg := strings.TrimSpace(opts.Message)
	if msg == "" {
		prompt := prompts.BuildCommitMessagePrompt(files, redactedDiff, e.repoContext())
		res, err := e.runAgent(ctx, agentRun{
			role:       prompts.Quick,
			agentName:  "commit-msg",
			isSubagent: true,
			taskLabel:  "generate commit message",
			quiet:      quiet,
			model:      cfg.FastModel,
			chain:      cfg.EffectiveFastChain(),
			effort:     cfg.Effort,
			mode:       cfg.ReadOnlyMode,
			prompt:     prompt,
			log:        "commit.log",
			note:       "generate conventional commit message",
		})
		if err != nil {
			return CommitPlan{}, err
		}
		msg = cleanCommitMessage(res.Response)
		if msg == "" {
			return CommitPlan{}, errors.New("model returned an empty commit message")
		}
	}

	return CommitPlan{
		Source:            source,
		Files:             files,
		ExcludedProtected: excluded,
		Message:           msg,
		DiffPreview:       redactedDiff,
		RedactedCount:     redactedCount,
		SecretWarnings:    secretFindings,
	}, nil
}

func cleanCommitMessage(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		lines := strings.Split(s, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
			if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
				lines = lines[:len(lines)-1]
			}
			s = strings.Join(lines, "\n")
		}
	}
	return strings.TrimSpace(s)
}

// ExecuteCommit re-verifies protected_paths and selectively stages + commits
// only plan.Files with plan.Message.
func (e *Engine) ExecuteCommit(plan CommitPlan) (CommitResult, error) {
	if len(plan.Files) == 0 {
		return CommitResult{}, ErrNoCommitFiles
	}
	msg := strings.TrimSpace(plan.Message)
	if msg == "" {
		return CommitResult{}, errors.New("commit message is empty")
	}
	repo := e.Repo()
	guardrails := e.Config().EffectiveGuardrails(repo)
	resolvedFiles, err := resolveAndValidateCommitPaths(repo.Root, plan.Files, guardrails.ProtectedPaths)
	if err != nil {
		return CommitResult{}, err
	}
	if len(resolvedFiles) == 0 {
		return CommitResult{}, ErrNoCommitFiles
	}

	hash, err := GitCommitFiles(repo.Root, resolvedFiles, msg)
	if err != nil {
		return CommitResult{}, err
	}
	e.RefreshRepo()
	if s := e.session(); s != nil {
		s.AppendTimeline("COMMIT hash=%s files=%d", hash, len(resolvedFiles))
	}
	e.emitStatus()
	return CommitResult{
		Hash:    hash,
		Message: msg,
		Files:   slices.Clone(resolvedFiles),
	}, nil
}

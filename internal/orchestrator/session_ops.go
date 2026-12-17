package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// SessionNode represents one entry in the hierarchical `/tree` session list.
type SessionNode struct {
	Session *Session
	Depth   int
}

// RenameSession assigns a human-friendly name to the active session.
func (e *Engine) RenameSession(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("session name cannot be empty")
	}
	s := e.session()
	if s == nil {
		return errors.New("no active session")
	}
	e.update(func(s *Session) {
		s.Name = name
		s.AppendTimeline("RENAME name=%q", name)
	})
	e.info(LSuccess, "✓ Session %s renamed to %q.", s.ID, name)
	return nil
}

// ForkSession duplicates the current session (state, SPEC, PLAN, COMPACT,
// DISCOVERY, snapshots, and attachments) into a new session with ParentID set
// to the source session, and makes the fork active.
func (e *Engine) ForkSession(name string) (*Session, error) {
	if e.Busy() {
		return nil, ErrBusy
	}
	src := e.session()
	if src == nil {
		return nil, errors.New("no active session to fork")
	}
	repo := e.Repo()
	forkName := strings.TrimSpace(name)
	if forkName == "" {
		base := src.Name
		if base == "" {
			base = oneLineStr(src.Task, 32)
		}
		forkName = base + " (fork)"
	}

	now := time.Now()
	dst := *src
	dst.ID = newID()
	dst.ParentID = src.ID
	dst.Name = forkName
	dst.CreatedAt = now
	dst.UpdatedAt = now
	dst.ConvInterviewer = ""
	dst.ConvPlanner = ""
	dst.ConvCoder = ""
	dst.ForceReset = true
	dst.Discovery = slices.Clone(src.Discovery)
	dst.DirectHistory = slices.Clone(src.DirectHistory)
	dst.PinnedFiles = slices.Clone(src.PinnedFiles)
	dst.Snapshots = slices.Clone(src.Snapshots)
	dst.Attempts = slices.Clone(src.Attempts)
	dst.dir = filepath.Join(SessionsRoot(repo), dst.ID)

	if err := os.MkdirAll(filepath.Join(dst.dir, "logs"), 0o755); err != nil {
		return nil, fmt.Errorf("create fork directory: %w", err)
	}
	for _, doc := range []string{"GOAL.md", "SPEC.md", "PLAN.md", "COMPACT.md", "DISCOVERY.md", "CHAT.md", "SUMMARY.md"} {
		if body := src.ReadDoc(doc); body != "" {
			if err := dst.WriteDoc(doc, body); err != nil {
				return nil, fmt.Errorf("copy %s: %w", doc, err)
			}
		}
	}
	if err := copyDirIfExists(filepath.Join(src.dir, "attachments"), filepath.Join(dst.dir, "attachments")); err != nil {
		return nil, fmt.Errorf("copy attachments: %w", err)
	}
	if err := dst.Save(); err != nil {
		return nil, fmt.Errorf("save forked session: %w", err)
	}
	dst.AppendTimeline("FORK from=%s name=%q", src.ID, forkName)

	e.mu.Lock()
	e.sess = &dst
	e.mu.Unlock()
	e.resetRateLimits()
	e.emit(DocsMsg{Goal: dst.ReadDoc("GOAL.md"), Spec: dst.ReadDoc("SPEC.md"), Plan: dst.ReadDoc("PLAN.md")})
	e.emitStatus()
	e.info(LSuccess, "⑂ Fork created: %s (%q) from parent %s", dst.ID, forkName, src.ID)
	return &dst, nil
}

// HandoffSession spawns a fresh, low-context child session seeded with a
// structured compaction handoff and GOAL/SPEC/PLAN docs while keeping the
// parent session intact and resumable.
func (e *Engine) HandoffSession(focus string) (*Session, error) {
	if e.Busy() {
		return nil, ErrBusy
	}
	src := e.session()
	if src == nil {
		return nil, errors.New("no active session to handoff")
	}

	repo := e.Repo()
	focusText := strings.TrimSpace(focus)
	note := fmt.Sprintf("Session handoff from %s at %s", src.ID, time.Now().Format("15:04:05"))
	if focusText != "" {
		note += " · focus: " + focusText
	}

	base := src.Name
	if base == "" {
		base = oneLineStr(src.Task, 32)
	}
	handoffName := base + " (handoff)"

	id := newID()
	for id == src.ID {
		id = newID()
	}

	repoCwd := src.RepoCwd
	if repoCwd == "" {
		repoCwd = repo.Cwd
	}

	now := time.Now()
	dst := Session{
		ID:             id,
		Name:           handoffName,
		ParentID:       src.ID,
		Provider:       src.Provider,
		ExecMode:       src.ExecMode,
		RepoCwd:        repoCwd,
		Task:           src.Task,
		Phase:          src.Phase,
		Status:         src.Status,
		MaxIter:        src.MaxIter,
		CompletedIter:  src.CompletedIter,
		CurrentIter:    src.CurrentIter,
		VerifyStatus:   src.VerifyStatus,
		Verdict:        src.Verdict,
		LastFailure:    src.LastFailure,
		LastFeedback:   src.LastFeedback,
		CompactionNote: note,
		ForceReset:     true,
		PinnedFiles:    slices.Clone(src.PinnedFiles),
		Attempts:       slices.Clone(src.Attempts),
		CreatedAt:      now,
		UpdatedAt:      now,
		dir:            filepath.Join(SessionsRoot(repo), id),
	}
	if src.Goal != nil {
		g := *src.Goal
		g.SuccessCriteria = slices.Clone(src.Goal.SuccessCriteria)
		dst.Goal = &g
	}

	handoff := BuildCompactionHandoff(&dst, repo.Cwd)
	if err := os.MkdirAll(filepath.Join(dst.dir, "logs"), 0o755); err != nil {
		return nil, fmt.Errorf("create handoff directory: %w", err)
	}
	for _, doc := range []string{"GOAL.md", "SPEC.md", "PLAN.md"} {
		if body := src.ReadDoc(doc); body != "" {
			if err := dst.WriteDoc(doc, body); err != nil {
				return nil, fmt.Errorf("copy %s: %w", doc, err)
			}
		}
	}
	if err := dst.WriteDoc("COMPACT.md", handoff); err != nil {
		return nil, fmt.Errorf("write COMPACT.md: %w", err)
	}
	if err := dst.Save(); err != nil {
		return nil, fmt.Errorf("save handoff session: %w", err)
	}
	dst.AppendTimeline("HANDOFF from=%s (%d bytes) focus=%q", src.ID, len(handoff), focusText)

	e.mu.Lock()
	e.sess = &dst
	e.directConv = ""
	e.askConv = ""
	e.lastInputTokens = 0
	e.planCache.valid = false
	e.pinnedFiles = slices.Clone(dst.PinnedFiles)
	e.telemetry = SessionTelemetry{}
	e.mu.Unlock()

	e.resetRateLimits()
	e.emit(DocsMsg{Goal: dst.ReadDoc("GOAL.md"), Spec: dst.ReadDoc("SPEC.md"), Plan: dst.ReadDoc("PLAN.md")})
	e.emit(MarkdownMsg{Body: "## 🔀 Session Handoff\n\n" + handoff})
	e.emitStatus()
	e.info(LSuccess, "🔀 Handoff created: %s (%q) from parent %s", dst.ID, handoffName, src.ID)
	return &dst, nil
}

func copyDirIfExists(srcDir, dstDir string) error {
	ents, err := os.ReadDir(srcDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(dstDir, e.Name()), b); err != nil {
			return err
		}
	}
	return nil
}

// AllSessions returns all sessions for the repo (including completed ones),
// sorted newest first.
func (e *Engine) AllSessions() []*Session { return ListSessions(e.Repo(), false) }

// BuildSessionTree arranges sessions in parent -> child hierarchy (depth 0 for
// roots or sessions whose parent no longer exists).
func BuildSessionTree(sessions []*Session) []SessionNode {
	byID := make(map[string]*Session, len(sessions))
	children := make(map[string][]*Session)
	for _, s := range sessions {
		byID[s.ID] = s
	}
	var roots []*Session
	for _, s := range sessions {
		if s.ParentID != "" && byID[s.ParentID] != nil && s.ParentID != s.ID {
			children[s.ParentID] = append(children[s.ParentID], s)
		} else {
			roots = append(roots, s)
		}
	}
	var out []SessionNode
	visited := make(map[string]bool, len(sessions))
	var walk func(s *Session, depth int)
	walk = func(s *Session, depth int) {
		if visited[s.ID] {
			return
		}
		visited[s.ID] = true
		out = append(out, SessionNode{Session: s, Depth: depth})
		for _, ch := range children[s.ID] {
			walk(ch, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	for _, s := range sessions {
		walk(s, 0)
	}
	return out
}

// ExportSession writes a Markdown summary of the active session (SPEC, PLAN,
// SUMMARY, COMPACT, discovery transcript, and attempts) to outPath, defaulting
// to ~/.local/share/orbit/exports/<repo>-<session>.md so the repo stays clean.
func (e *Engine) ExportSession(outPath string) (string, error) {
	s := e.session()
	if s == nil {
		return "", errors.New("no active session to export")
	}
	repo := e.Repo()
	target := strings.TrimSpace(outPath)
	if target == "" {
		target = filepath.Join(ExportsDir(), fmt.Sprintf("%s-%s.md", sanitizeName(repo.Name), s.ID))
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(repo.Cwd, target)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", fmt.Errorf("create export directory: %w", err)
	}

	var b strings.Builder
	title := s.ID
	if s.Name != "" {
		title = s.Name + " (" + s.ID + ")"
	}
	fmt.Fprintf(&b, "# orbit Session Export: %s\n\n", title)
	fmt.Fprintf(&b, "- **Repo:** `%s` (`%s`)\n", repo.Name, repo.Branch)
	fmt.Fprintf(&b, "- **Task:** %s\n", s.Task)
	fmt.Fprintf(&b, "- **Status / Phase:** `%s` / `%s` (iteration %d/%d)\n", s.Status, s.Phase, s.CompletedIter, s.MaxIter)
	if s.ParentID != "" {
		fmt.Fprintf(&b, "- **Forked from:** `%s`\n", s.ParentID)
	}
	fmt.Fprintf(&b, "- **Total Tokens:** %d\n\n", s.TotalTokens)

	for _, doc := range []struct{ title, file string }{
		{"Summary", "SUMMARY.md"},
		{"Goal Contract", "GOAL.md"},
		{"SPEC", "SPEC.md"},
		{"PLAN", "PLAN.md"},
		{"Compaction Handoff", "COMPACT.md"},
	} {
		if body := strings.TrimSpace(s.ReadDoc(doc.file)); body != "" {
			fmt.Fprintf(&b, "---\n\n## %s (%s)\n\n%s\n\n", doc.title, doc.file, body)
		}
	}
	if tr := strings.TrimSpace(s.Transcript()); tr != "" {
		fmt.Fprintf(&b, "---\n\n## Discovery Transcript\n\n%s\n\n", tr)
	}
	if len(s.Attempts) > 0 {
		b.WriteString("---\n\n## Iteration History\n\n")
		for _, a := range s.Attempts {
			fmt.Fprintf(&b, "- Iteration %d (`%s`, `%s`): %s\n", a.Iter, a.Model, a.Outcome, a.Summary)
		}
	}
	if err := writeFileAtomic(target, []byte(b.String())); err != nil {
		return "", err
	}
	return target, nil
}

func sanitizeName(s string) string {
	r := strings.NewReplacer("/", "-", "\\", "-", " ", "_", ":", "-")
	return r.Replace(s)
}

// SaveAttachment writes pasted binary image data into the session attachments
// directory (or repo-level attachments folder if no session is active yet) so
// the target working tree remains clutter-free.
func (e *Engine) SaveAttachment(ext string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("attachment data is empty")
	}
	if ext == "" {
		ext = ".png"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	dir := filepath.Join(SessionsRoot(e.Repo()), "attachments")
	if s := e.session(); s != nil {
		dir = filepath.Join(s.Dir(), "attachments")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create attachments directory: %w", err)
	}
	name := fmt.Sprintf("img-%s%s", time.Now().Format("20060102-150405.000"), ext)
	p := filepath.Join(dir, name)
	if err := writeFileAtomic(p, data); err != nil {
		return "", err
	}
	return p, nil
}

// ReloadPlanFromDisk refreshes the UI Plan tab after an external $EDITOR edit
// to PLAN.md in the session directory.
func (e *Engine) ReloadPlanFromDisk() bool {
	s := e.session()
	if s == nil {
		return false
	}
	goal, spec, plan := s.ReadDoc("GOAL.md"), s.ReadDoc("SPEC.md"), s.ReadDoc("PLAN.md")
	e.mu.Lock()
	e.planCache.valid = false
	e.mu.Unlock()
	s.AppendTimeline("PLAN reloaded after external editor (%d bytes)", len(plan))
	e.emit(DocsMsg{Goal: goal, Spec: spec, Plan: plan})
	e.emitStatus()
	return true
}

// ActivePlanPath returns the path to the active session's PLAN.md (if any).
func (e *Engine) ActivePlanPath() string {
	s := e.session()
	if s == nil {
		return ""
	}
	p := filepath.Join(s.Dir(), "PLAN.md")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

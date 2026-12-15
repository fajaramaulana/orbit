package orchestrator

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// RuntimeStatus is written atomically to ~/.local/share/orbit/status/<pid>.json
// so external monitors such as `herdr` or tmux scripts can inspect orbit.
type RuntimeStatus struct {
	PID           int       `json:"pid"`
	RepoName      string    `json:"repo_name"`
	RepoPath      string    `json:"repo_path"`
	Branch        string    `json:"branch"`
	Worktree      string    `json:"worktree,omitempty"`
	SessionID     string    `json:"session_id"`
	SessionName   string    `json:"session_name,omitempty"`
	GoalObjective string    `json:"goal,omitempty"`
	Mode          ExecMode  `json:"mode"`
	Phase         Phase     `json:"phase"`
	State         string    `json:"state"` // idle | working | waiting | paused | done | error
	Iter          int       `json:"iter"`
	MaxIter       int       `json:"max_iter"`
	Provider      string    `json:"provider,omitempty"`
	Model         string    `json:"model"`
	PlanProgress  string    `json:"plan_progress,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// RuntimeState maps a Snapshot to one of: idle, working, waiting, paused, done, error.
func RuntimeState(s Snapshot) string {
	if s.Busy {
		return "working"
	}
	switch s.Status {
	case StatusDiscovery, StatusAwaitApprov:
		return "waiting"
	case StatusPaused, StatusInterrupted:
		return "paused"
	case StatusMaxIter:
		return "error"
	case StatusSuccess:
		return "done"
	default:
		return "idle"
	}
}

// BuildRuntimeStatus constructs a RuntimeStatus payload from snap and repo.
func BuildRuntimeStatus(pid int, snap Snapshot, repo RepoInfo) RuntimeStatus {
	prog := ""
	if snap.PlanTotal > 0 {
		prog = fmt.Sprintf("%d/%d", snap.PlanDone, snap.PlanTotal)
		if snap.PlanCurrent != "" {
			prog += " " + snap.PlanCurrent
		}
	}
	return RuntimeStatus{
		PID:           pid,
		RepoName:      repo.Name,
		RepoPath:      repo.Cwd,
		Branch:        repo.Branch,
		Worktree:      repo.WorktreeName,
		SessionID:     snap.SessionID,
		SessionName:   snap.SessionName,
		GoalObjective: snap.GoalObjective,
		Mode:          snap.ExecMode,
		Phase:         snap.Phase,
		State:         RuntimeState(snap),
		Iter:          snap.Iter,
		MaxIter:       snap.MaxIter,
		Provider:      snap.Provider,
		Model:         snap.Model,
		PlanProgress:  prog,
		UpdatedAt:     time.Now(),
	}
}

func statusFilePath(pid int) string {
	return filepath.Join(StatusDir(), fmt.Sprintf("%d.json", pid))
}

func (e *Engine) writeStatusFile(snap Snapshot) {
	dir := StatusDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	st := BuildRuntimeStatus(os.Getpid(), snap, e.Repo())
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(statusFilePath(st.PID), b)
}

func (e *Engine) removeStatusFile() {
	_ = os.Remove(statusFilePath(os.Getpid()))
}

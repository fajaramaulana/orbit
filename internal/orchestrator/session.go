package orchestrator

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Phase of the 5-phase state machine (as shown in the header).
type Phase string

const (
	PhaseIdle      Phase = "IDLE"
	PhaseDiscovery Phase = "DISCOVERY"
	PhasePlan      Phase = "PLAN"
	PhaseCode      Phase = "CODE"
	PhaseVerify    Phase = "VERIFY"
	PhaseReview    Phase = "REVIEW"
)

// Phases in display order.
var Phases = []Phase{PhaseIdle, PhaseDiscovery, PhasePlan, PhaseCode, PhaseVerify, PhaseReview}

// Session statuses.
const (
	StatusActive      = "active" // ongoing ASK / DIRECT conversation; resumable
	StatusDiscovery   = "discovery"
	StatusPlanning    = "planning"
	StatusAwaitApprov = "awaiting_approval"
	StatusRunning     = "running"
	StatusPaused      = "paused" // rate limit / error; resumable
	StatusInterrupted = "interrupted"
	StatusMaxIter     = "max_iter"
	StatusSuccess     = "success"
	StatusCancelled   = "cancelled"
)

// Message is one discovery exchange.
type Message struct {
	Role string    `json:"role"` // user | assistant
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// SnapshotMeta records a non-destructive git snapshot taken before an iteration.
type SnapshotMeta struct {
	Iter      int       `json:"iter"`
	Hash      string    `json:"hash"`
	DiffStat  string    `json:"diff_stat"`
	CreatedAt time.Time `json:"created_at"`
}

// IterAttempt records the outcome of one coding/verification/review iteration
// for structured compaction handoffs and stuck-loop detection.
type IterAttempt struct {
	Iter    int    `json:"iter"`
	Model   string `json:"model"`
	Outcome string `json:"outcome"` // verify_fail | review_reject | coder_error | watchdog_stuck | approve
	Summary string `json:"summary"`
	ErrHash string `json:"err_hash,omitempty"`
}

// Session is the persisted checkpoint (state.json).
type Session struct {
	ID              string            `json:"id"`
	Name            string            `json:"name,omitempty"`
	ParentID        string            `json:"parent_id,omitempty"`
	Provider        string            `json:"provider,omitempty"`
	ExecMode        ExecMode          `json:"exec_mode,omitempty"`
	RepoCwd         string            `json:"repo_cwd"`
	Task            string            `json:"task"`
	Goal            *GoalContract     `json:"goal,omitempty"`
	Phase           Phase             `json:"phase"`
	Status          string            `json:"status"`
	PauseReason     string            `json:"pause_reason,omitempty"`
	MaxIter         int               `json:"max_iter"`
	CompletedIter   int               `json:"completed_iter"`
	CurrentIter     int               `json:"current_iter"`
	ResumeAt        string            `json:"resume_at,omitempty"` // "" | "review"
	ConvInterviewer string            `json:"conv_interviewer,omitempty"`
	ConvPlanner     string            `json:"conv_planner,omitempty"`
	ConvCoder       string            `json:"conv_coder,omitempty"`
	ConvDirect      string            `json:"conv_direct,omitempty"`
	ConvAsk         string            `json:"conv_ask,omitempty"`
	CoderConvIter   int               `json:"coder_conv_iter,omitempty"` // iteration that opened ConvCoder
	ForceReset      bool              `json:"force_reset,omitempty"`
	FastFails       int               `json:"fast_fails"`
	LastFailure     string            `json:"last_failure,omitempty"` // verify | review | coder_error
	LastFeedback    string            `json:"last_feedback,omitempty"`
	LastErrHash     string            `json:"last_err_hash,omitempty"`
	SameErrCount    int               `json:"same_err_count,omitempty"`
	ToolLoopCount   int               `json:"tool_loop_count,omitempty"`
	CompactionNote  string            `json:"compaction_note,omitempty"`
	VerifyStatus    string            `json:"verify_status"`
	Verdict         string            `json:"verdict"`
	LastModel       string            `json:"last_model,omitempty"`
	Discovery       []Message         `json:"discovery"`
	DirectHistory   []Message         `json:"direct_history,omitempty"`
	PinnedFiles     []string          `json:"pinned_files,omitempty"`
	Snapshots       []SnapshotMeta    `json:"snapshots,omitempty"`
	Attempts        []IterAttempt     `json:"attempts,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
	TotalTokens     int               `json:"total_tokens"`
	LastInputTokens int               `json:"last_input_tokens,omitempty"`
	Telemetry       *SessionTelemetry `json:"telemetry,omitempty"`

	dir string
}

var planDocWriteGen atomic.Uint64

// NewSession creates and persists a fresh session for repo.
func NewSession(repo RepoInfo, task string, maxIter int) (*Session, error) {
	s := &Session{
		ID:           newID(),
		RepoCwd:      repo.Cwd,
		Task:         task,
		Phase:        PhaseDiscovery,
		Status:       StatusDiscovery,
		MaxIter:      maxIter,
		VerifyStatus: "-",
		Verdict:      "-",
		CreatedAt:    time.Now(),
	}
	s.dir = filepath.Join(SessionsRoot(repo), s.ID)
	if err := os.MkdirAll(filepath.Join(s.dir, "logs"), 0o755); err != nil {
		return nil, err
	}
	return s, s.Save()
}

func newID() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// SessionsRoot is ~/.local/share/orbit/sessions/<repo-hash>.
func SessionsRoot(repo RepoInfo) string {
	return filepath.Join(DataDir(), "sessions", repo.Hash)
}

// Dir is the session state directory.
func (s *Session) Dir() string { return s.dir }

// LogPath returns a path inside logs/.
func (s *Session) LogPath(name string) string { return filepath.Join(s.dir, "logs", name) }

// Save writes state.json atomically.
func (s *Session) Save() error {
	s.UpdatedAt = time.Now()
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir, "state.json"), b)
}

// ReadDoc returns SPEC.md / PLAN.md content ("" when absent).
func (s *Session) ReadDoc(name string) string {
	b, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		return ""
	}
	return string(b)
}

// WriteDoc writes SPEC.md / PLAN.md / other docs in the session dir.
func (s *Session) WriteDoc(name, content string) error {
	err := writeFileAtomic(filepath.Join(s.dir, name), []byte(strings.TrimSpace(content)+"\n"))
	if err == nil && name == "PLAN.md" {
		planDocWriteGen.Add(1)
	}
	return err
}

// AppendTimeline appends a human-readable line to logs/timeline.log.
func (s *Session) AppendTimeline(format string, a ...any) {
	f, err := os.OpenFile(s.LogPath("timeline.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	if _, err := fmt.Fprintf(f, "%s  %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, a...)); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}
}

// RecordSnapshot inserts or updates the snapshot metadata for an iteration.
func (s *Session) RecordSnapshot(meta SnapshotMeta) {
	for i := range s.Snapshots {
		if s.Snapshots[i].Iter == meta.Iter {
			s.Snapshots[i] = meta
			return
		}
	}
	s.Snapshots = append(s.Snapshots, meta)
	sort.Slice(s.Snapshots, func(i, j int) bool { return s.Snapshots[i].Iter < s.Snapshots[j].Iter })
}

// RecordAttempt appends an iteration attempt summary (bounded to last 20).
func (s *Session) RecordAttempt(a IterAttempt) {
	s.Attempts = append(s.Attempts, a)
	if len(s.Attempts) > 20 {
		s.Attempts = s.Attempts[len(s.Attempts)-20:]
	}
}

// Transcript renders the discovery conversation as markdown.
func (s *Session) Transcript() string {
	var b strings.Builder
	for _, m := range s.Discovery {
		who := "USER"
		if m.Role == "assistant" {
			who = "INTERVIEWER"
		}
		fmt.Fprintf(&b, "## %s\n%s\n\n", who, strings.TrimSpace(m.Text))
	}
	return strings.TrimSpace(b.String())
}

// DirectTranscript renders the saved ASK / DIRECT conversation history as markdown.
func (s *Session) DirectTranscript() string {
	var b strings.Builder
	for _, m := range s.DirectHistory {
		who := "USER"
		if m.Role == "assistant" {
			who = "ASSISTANT"
		}
		fmt.Fprintf(&b, "## %s\n%s\n\n", who, strings.TrimSpace(m.Text))
	}
	return strings.TrimSpace(b.String())
}

// LoadSession reads a session by id.
func LoadSession(repo RepoInfo, id string) (*Session, error) {
	dir := filepath.Join(SessionsRoot(repo), id)
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	s.dir = dir
	return &s, nil
}

// ListSessions returns sessions for repo, newest first. When resumableOnly is
// set, finished (success/cancelled) sessions are excluded.
func ListSessions(repo RepoInfo, resumableOnly bool) []*Session {
	root := SessionsRoot(repo)
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []*Session
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		s, err := LoadSession(repo, e.Name())
		if err != nil {
			continue
		}
		if resumableOnly && (s.Status == StatusSuccess || s.Status == StatusCancelled) {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

package orchestrator

import (
	"time"

	"github.com/fajaramaulana/orbit/internal/prompts"
	"github.com/fajaramaulana/orbit/internal/runner"
	"github.com/fajaramaulana/orbit/internal/verifier"
)

// Msg is anything the engine reports to the UI.
type Msg interface{ isMsg() }

// InputMode tells the UI what the prompt box should do next.
type InputMode int

const (
	AwaitIdle      InputMode = iota // new task / slash commands
	AwaitDiscovery                  // answer interviewer questions (or /done)
	AwaitApproval                   // y / r / c approval bar
)

// Level of an informational line.
type Level int

const (
	LInfo Level = iota
	LWarn
	LError
	LSuccess
	LDim
)

// AgentActivity tracks one live or recently completed agent/subagent turn.
type AgentActivity struct {
	ID          string
	Name        string // e.g. "coder", "subagent:research", "parallel-1"
	Role        string
	Model       string
	Status      string // running | done | failed
	CurrentTool string
	Task        string
	IsSubagent  bool
	Tokens      int
	StartedAt   time.Time
	Duration    time.Duration
}

// Snapshot is a consistent copy of engine state for the header/status bar.
type Snapshot struct {
	SessionID        string
	SessionName      string
	GoalObjective    string
	Status           string
	PauseReason      string
	Task             string
	Phase            Phase
	ExecMode         ExecMode
	Iter             int
	MaxIter          int
	Provider         string
	Capabilities     runner.Capabilities
	Model            string
	ActiveRole       string
	Heavy            string
	Fast             string
	Verify           string
	Verdict          string
	Busy             bool
	Job              string
	StartedAt        time.Time
	Tokens           int
	ContextTokens    int
	ContextWindow    int
	ContextPct       int
	PlanDone         int
	PlanTotal        int
	PlanCurrent      string
	QueueLen         int
	BashCount        int
	PinnedCount      int
	Caveman          string
	TokenCompress    bool
	Effort           string
	EconomyMode      bool
	MemoryBackend    string
	SkillsEnabled    bool
	InstinctsEnabled bool
	SavedTokens      int
	Agents           []AgentActivity
	Await            InputMode
}

type (
	// StatusMsg carries a fresh snapshot.
	StatusMsg struct{ Snap Snapshot }
	// PhaseMsg announces a phase banner.
	PhaseMsg struct {
		Phase Phase
		Title string
	}
	// AgentStartMsg is sent when an agy subprocess starts.
	AgentStartMsg struct {
		Role  prompts.Role
		Model string
		Note  string
	}
	// AgentEventMsg forwards one parsed agy event.
	AgentEventMsg struct {
		Role prompts.Role
		Ev   runner.Event
	}
	// AgentEndMsg is sent when an agy subprocess finished.
	AgentEndMsg struct {
		Role     prompts.Role
		OK       bool
		Usage    *runner.Usage
		Duration time.Duration
	}
	// InfoMsg is a status line for the stream.
	InfoMsg struct {
		Level Level
		Text  string
	}
	// VerifyStartMsg / VerifyLineMsg / VerifyEndMsg stream local verification.
	VerifyStartMsg struct{ Step verifier.Step }
	VerifyLineMsg  struct {
		Step verifier.Step
		Line string
	}
	VerifyEndMsg struct{ Result verifier.StepResult }
	// MarkdownMsg asks the UI to render a markdown block.
	MarkdownMsg struct{ Body string }
	// DocsMsg carries updated GOAL.md / SPEC.md / PLAN.md.
	DocsMsg struct{ Goal, Spec, Plan string }
	// AwaitMsg switches the input box mode.
	AwaitMsg struct {
		Mode InputMode
		Hint string
	}
	// ClearMsg resets the stream viewport.
	ClearMsg struct{}
)

func (StatusMsg) isMsg()      {}
func (PhaseMsg) isMsg()       {}
func (AgentStartMsg) isMsg()  {}
func (AgentEventMsg) isMsg()  {}
func (AgentEndMsg) isMsg()    {}
func (InfoMsg) isMsg()        {}
func (VerifyStartMsg) isMsg() {}
func (VerifyLineMsg) isMsg()  {}
func (VerifyEndMsg) isMsg()   {}
func (MarkdownMsg) isMsg()    {}
func (DocsMsg) isMsg()        {}
func (AwaitMsg) isMsg()       {}
func (ClearMsg) isMsg()       {}

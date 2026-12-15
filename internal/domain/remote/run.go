// Package remote defines the domain types for remotely driven agent runs.
// It is transport-agnostic: no HTTP, SSE or JSON concerns live here.
package remote

import (
	"errors"
	"time"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
)

var (
	ErrRunNotFound = errors.New("run not found")
	ErrTooManyRuns = errors.New("too many active runs")
	ErrInvalidRun  = errors.New("invalid run request")
	// ErrApprovalClosed means the approval prompt can no longer be answered.
	ErrApprovalClosed = errors.New("approval request is closed")
)

// Status is the lifecycle of one run.
type Status string

const (
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// StartRequest is a validated request to start one turn in one workspace.
type StartRequest struct {
	Prompt string
	// Workdir is the sandbox root set by the composition root. The HTTP adapter
	// never accepts it from a client; every run shares the -C directory.
	Workdir string
	// SessionID optionally restores saved history (validated before any IO).
	SessionID string
}

func (r StartRequest) Validate() error {
	if r.Prompt == "" {
		return errors.New("prompt is required")
	}
	return nil
}

// Run is the state of one remotely driven turn.
type Run struct {
	ID      string
	Status  Status
	Started time.Time
	// Finished is zero while the run is running.
	Finished time.Time
	Error    string
	// PromptIn/CompletionOut are session token totals for this run.
	PromptIn, CompletionOut int
}

// EventKind tags the payload of one observer event.
type EventKind string

const (
	EventAssistantText    EventKind = "assistant_text"
	EventToolCall         EventKind = "tool_call"
	EventToolResult       EventKind = "tool_result"
	EventUsage            EventKind = "usage"
	EventApprovalRequest  EventKind = "approval_request"
	EventStatus           EventKind = "status"
	EventTranscript       EventKind = "transcript"
	EventSessionSaved     EventKind = "session_saved"
	EventSessionSaveError EventKind = "session_save_error"
)

// Event is one bounded observation from a run, delivered in order to subscribers.
type Event struct {
	Kind EventKind
	// At is set by the runner; adapters must not invent it.
	At time.Time

	Text     string
	Call     *conversation.ToolCall
	Output   string
	Err      string
	Usage    *llm.Usage
	Status   Status
	RunID    string
	Messages []conversation.Message
}

// Approval is the client's answer to an EventApprovalRequest.
type Approval struct {
	CallID string
	Allow  bool
}

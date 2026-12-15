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
	// ErrFileNotChanged means the run did not write that path.
	ErrFileNotChanged = errors.New("file not changed by this run")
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
	// Prompt is the start of the prompt, for listing runs.
	Prompt string
	// SessionID is the id given at start, else the one assigned when saved.
	SessionID string
	// PendingApprovals counts approval requests waiting for an answer.
	PendingApprovals int
	// FilesChanged counts distinct workspace files written by this run.
	FilesChanged int
	// AutoApprove means the owner chose "always allow" for this run's
	// session: approval requests are allowed without asking.
	AutoApprove bool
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
	// EventApprovalClosed reports that an approval request was answered,
	// timed out or ended with the run; Allow says which way it went.
	EventApprovalClosed EventKind = "approval_closed"
	// EventFileChanged reports a workspace file the run created or modified.
	EventFileChanged EventKind = "file_changed"
	// EventAutoApprove reports auto-approve being turned on or off; Allow
	// carries the new state.
	EventAutoApprove EventKind = "auto_approve"
)

// Event is one bounded observation from a run, delivered in order to subscribers.
type Event struct {
	Kind EventKind
	// At and Seq are set by the runner; adapters must not invent them. Seq is
	// the event's index in the run's journal.
	At  time.Time
	Seq int

	// Deadline is when an approval request is denied automatically.
	Deadline time.Time
	// Allow is the outcome carried by EventApprovalClosed.
	Allow bool
	// File is set on EventFileChanged.
	File *FileChange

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
	// Always (with Allow) also turns on auto-approve for the run's session,
	// like the CLI's "[a]lways".
	Always bool
}

// FileChange is a workspace file a run created or modified, by its path
// relative to the sandbox root (always forward slashes).
type FileChange struct {
	Path    string
	Created bool
	At      time.Time
}

// FileDiff is a changed file's content before the run first touched it and now.
// Content is capped; Truncated says a side was cut, Binary that it is not text.
type FileDiff struct {
	Path                  string
	Before, After         string
	ExistedBefore, Exists bool
	Truncated, Binary     bool
}

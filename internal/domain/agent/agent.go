// Package agent defines the port for delegating work to a subordinate agent.
// It belongs to the domain so the application use case and its delivery
// adapters can depend on an abstraction rather than a concrete runner.
package agent

import (
	"context"
	"errors"
)

// ErrNoDelegator is returned when a delegation tool has no use case wired.
var ErrNoDelegator = errors.New("delegation is not configured")

// Request is one self-contained task handed to a child agent. The child gets a
// fresh conversation, so the parent must include all necessary context.
type Request struct {
	// Label names the task in the returned report (and in progress output).
	Label string
	// Prompt is the complete instruction for this task.
	Prompt string
}

// Report is the outcome of one delegated task. A child failure is captured in
// Error rather than returned, so the parent model can see every sibling's
// result and decide how to proceed.
type Report struct {
	Label  string
	Answer string
	Steps  int
	Error  string
}

// Delegator runs tasks in isolated child agents. Implementations own the
// child's conversation, tool registry, step budget and cancellation.
type Delegator interface {
	// Delegate runs tasks concurrently (up to the implementation's limit) and
	// returns one report per task, in the same order as tasks.
	Delegate(ctx context.Context, tasks []Request) ([]Report, error)
}

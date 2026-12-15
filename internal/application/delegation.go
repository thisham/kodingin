package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/thisham/kodingin/internal/domain/agent"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/tool"
)

const (
	// MaxDelegatedTasks bounds fan-out per call; the model can delegate again in
	// a later turn if it needs more work.
	MaxDelegatedTasks = 4
	// MaxDelegatedSteps bounds a child's model/tool loop, independent of the
	// parent's step cap, so one runaway child cannot consume the whole context.
	MaxDelegatedSteps = 10
	maxDelegatedChars = 12 << 10
)

// DelegationService is the use case behind the delegate_task tool. It builds
// read-only child agents, runs them concurrently and returns a single bounded
// summary for the parent model.
type DelegationService struct {
	client   llm.Client
	tools    *tool.Registry
	prompt   func(workdir string) string
	workdir  string
	maxTasks int
}

// NewDelegationService wires the child agent factory. prompt builds the child's
// system prompt for the workspace; tools must contain only read-only tools.
func NewDelegationService(client llm.Client, tools *tool.Registry, workdir string, prompt func(string) string) *DelegationService {
	return &DelegationService{client: client, tools: tools, workdir: workdir, prompt: prompt, maxTasks: MaxDelegatedTasks}
}

// Delegate implements agent.Delegator.
func (s *DelegationService) Delegate(ctx context.Context, tasks []agent.Request) ([]agent.Report, error) {
	if s == nil || s.client == nil || s.tools == nil {
		return nil, agent.ErrNoDelegator
	}
	if len(tasks) == 0 {
		return nil, errors.New("at least one task is required")
	}
	if len(tasks) > s.maxTasks {
		return nil, fmt.Errorf("too many tasks: %d (max %d)", len(tasks), s.maxTasks)
	}
	for _, t := range tasks {
		if strings.TrimSpace(t.Prompt) == "" {
			return nil, errors.New("task prompt is required")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// A child must never be able to write, run shell commands or delegate
	// again: recursion would make the step/context bounds meaningless.
	for _, t := range s.tools.All() {
		if t.Dangerous() || t.Name() == "delegate_task" {
			return nil, fmt.Errorf("delegation requires read-only tools; %q is not allowed", t.Name())
		}
	}

	reports := make([]agent.Report, len(tasks))
	var wg sync.WaitGroup
	for i, task := range tasks {
		wg.Add(1)
		go func(i int, task agent.Request) {
			defer wg.Done()
			reports[i] = s.runChild(ctx, task)
		}(i, task)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return reports, nil
}

// runChild never returns a Go error: child failures belong in the report so a
// sibling's useful answer is still delivered to the parent.
func (s *DelegationService) runChild(ctx context.Context, task agent.Request) agent.Report {
	report := agent.Report{Label: task.Label}
	prompt := SystemPrompt
	if s.prompt != nil {
		prompt = s.prompt
	}
	conv := conversation.New(prompt(s.workdir))
	child := NewAgent(s.client, s.tools, conv, MaxDelegatedSteps)
	obs := &delegationObserver{}
	if err := child.Ask(ctx, task.Prompt, obs); err != nil {
		report.Error = err.Error()
	}
	report.Answer = obs.answer.String()
	report.Steps = obs.steps
	return report
}

// delegationObserver counts model/tool steps and keeps the final assistant
// answer. Usage is deliberately not forwarded: child usage would otherwise be
// double-counted when the parent's observer reports the same session.
type delegationObserver struct {
	answer strings.Builder
	steps  int
}

func (o *delegationObserver) OnAssistantText(text string) {
	if o.answer.Len() > 0 {
		o.answer.WriteString("\n\n")
	}
	o.answer.WriteString(text)
}
func (o *delegationObserver) OnUsage(llm.Usage)                                 { o.steps++ }
func (o *delegationObserver) OnToolCall(conversation.ToolCall)                  {}
func (o *delegationObserver) OnToolResult(conversation.ToolCall, string, error) {}
func (o *delegationObserver) Approve(conversation.ToolCall) bool                { return false }

// FormatReports renders one bounded text result for the parent model.
func FormatReports(reports []agent.Report) string {
	var b strings.Builder
	for i, r := range reports {
		label := strings.TrimSpace(r.Label)
		if label == "" {
			label = fmt.Sprintf("task %d", i+1)
		}
		fmt.Fprintf(&b, "## %s\n", label)
		if r.Error != "" {
			fmt.Fprintf(&b, "error: %s\n", truncateText(r.Error, maxDelegatedChars))
		}
		if strings.TrimSpace(r.Answer) == "" {
			if r.Error == "" {
				b.WriteString("(no answer)\n")
			}
		} else {
			b.WriteString(truncateText(strings.TrimSpace(r.Answer), maxDelegatedChars))
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "steps: %d\n\n", r.Steps)
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncateText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + fmt.Sprintf("\n...[truncated %d bytes]", len(s)-limit)
}

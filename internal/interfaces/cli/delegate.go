package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/agent"
)

// DelegateTask exposes the delegation use case as a tool the parent agent can
// call. It lives in the delivery layer because it depends on the application
// use case (as the REPL does), keeping infrastructure pointing inward.
type DelegateTask struct{ Delegator agent.Delegator }

func (DelegateTask) Name() string { return "delegate_task" }
func (DelegateTask) Description() string {
	return "Run up to 4 independent read-only investigation tasks in parallel child agents. " +
		"Each task needs its own complete prompt and returns a summary. Use for exploration, not edits."
}
func (DelegateTask) Dangerous() bool { return false }
func (DelegateTask) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"tasks":{"type":"array","minItems":1,"maxItems":4,"items":{"type":"object","properties":{"label":{"type":"string","description":"Short name for this task"},"prompt":{"type":"string","description":"Complete self-contained instruction; the child has no conversation history"}},"required":["prompt"]}}},"required":["tasks"]}`)
}

type delegatedTask struct {
	Label  string `json:"label"`
	Prompt string `json:"prompt"`
}

func (t DelegateTask) Run(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Tasks []delegatedTask `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("delegate_task: %w", err)
	}
	if t.Delegator == nil {
		return "", fmt.Errorf("delegate_task: %w", agent.ErrNoDelegator)
	}
	tasks := make([]agent.Request, 0, len(a.Tasks))
	for i, d := range a.Tasks {
		label := strings.TrimSpace(d.Label)
		if label == "" {
			label = fmt.Sprintf("task %d", i+1)
		}
		tasks = append(tasks, agent.Request{Label: label, Prompt: d.Prompt})
	}
	reports, err := t.Delegator.Delegate(ctx, tasks)
	if err != nil {
		return "", fmt.Errorf("delegate_task: %w", err)
	}
	return application.FormatReports(reports), nil
}

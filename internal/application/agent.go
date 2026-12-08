// Package application holds use cases. The Agent orchestrates domain + ports; it knows nothing about HTTP or terminals.
package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/tool"
)

// Observer lets the presentation layer watch and gate the loop.
type Observer interface {
	OnAssistantText(text string)
	OnToolCall(call conversation.ToolCall)
	OnToolResult(call conversation.ToolCall, out string, err error)
	Approve(call conversation.ToolCall) bool
	OnUsage(u llm.Usage)
}

type Agent struct {
	llm         llm.Client
	tools       *tool.Registry
	conv        *conversation.Conversation
	maxSteps    int
	unlimited   bool
	maxMessages int
}

const defaultMaxMessages = 200

func NewAgent(c llm.Client, r *tool.Registry, conv *conversation.Conversation, maxSteps int) *Agent {
	return &Agent{llm: c, tools: r, conv: conv, maxSteps: maxSteps, maxMessages: defaultMaxMessages}
}

// SetMaxMessages bounds retained conversation history. It is primarily useful
// for long-running agents; the system prompt and complete recent turns remain.
func (a *Agent) SetMaxMessages(limit int) { a.maxMessages = limit }

// SetUnlimitedSteps disables the per-turn step cap when enabled. A turn is then
// bounded only by its context; cancellation still relies on the caller's
// context, so delivery layers should keep a way to interrupt a running turn.
func (a *Agent) SetUnlimitedSteps(enabled bool) { a.unlimited = enabled }

// UnlimitedSteps reports whether the per-turn step cap is disabled.
func (a *Agent) UnlimitedSteps() bool { return a.unlimited }

// MaxSteps is the configured per-turn step cap. It remains in force until
// SetUnlimitedSteps(true) is called.
func (a *Agent) MaxSteps() int { return a.maxSteps }

// StepLabel describes the effective limit for display in /agents and /status.
func (a *Agent) StepLabel() string {
	if a.unlimited {
		return "unlimited"
	}
	return fmt.Sprint(a.maxSteps)
}

// Tools returns the capabilities this agent can invoke, sorted by name.
func (a *Agent) Tools() []tool.Tool { return a.tools.All() }

func (a *Agent) Reset() { a.conv.Reset() }

const maxToolOutput = 20000

// Ask runs one user turn: call the model, run tools it asks for, repeat until it answers in text.
// With unlimited steps enabled, the loop is bounded only by ctx and the retained
// conversation; the caller is responsible for making cancellation reachable.
func (a *Agent) Ask(ctx context.Context, input string, obs Observer) (err error) {
	defer func() { a.conv.RetainRecent(a.maxMessages) }()
	a.conv.AddUser(input)
	for step := 0; a.unlimited || step < a.maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		msg, usage, err := a.llm.Complete(ctx, a.conv.Messages(), a.tools.All())
		if err != nil {
			return err
		}
		obs.OnUsage(usage)
		// Model adapters may not check ctx themselves; honour cancellation as
		// soon as a call returns so an unlimited turn can always be stopped.
		if err := ctx.Err(); err != nil {
			return err
		}
		a.conv.AddAssistant(msg)
		if msg.Content != "" {
			obs.OnAssistantText(msg.Content)
		}
		if len(msg.ToolCalls) == 0 {
			return nil
		}
		for _, call := range msg.ToolCalls {
			if err := ctx.Err(); err != nil {
				return err
			}
			a.conv.AddToolResult(call.ID, a.runTool(ctx, call, obs))
		}
	}
	return errors.New("stopped: max steps reached")
}

func (a *Agent) runTool(ctx context.Context, call conversation.ToolCall, obs Observer) string {
	obs.OnToolCall(call)
	t, err := a.tools.Get(call.Name)
	if err != nil {
		obs.OnToolResult(call, "", err)
		return "error: " + err.Error()
	}
	if t.Dangerous() && !obs.Approve(call) {
		obs.OnToolResult(call, "", errors.New("denied by user"))
		return "error: the user denied this action. Ask them how to proceed."
	}
	out, err := t.Run(ctx, []byte(call.Arguments))
	obs.OnToolResult(call, out, err)
	if len(out) > maxToolOutput {
		out = out[:maxToolOutput] + fmt.Sprintf("\n...[truncated %d bytes]", len(out)-maxToolOutput)
	}
	if err != nil {
		return fmt.Sprintf("error: %v\n%s", err, out)
	}
	return out
}

// Models exposes model switching when the LLM adapter supports it.
func (a *Agent) Models() (llm.ModelSelector, bool) {
	s, ok := a.llm.(llm.ModelSelector)
	return s, ok
}

// SetAPIKey swaps the credentials used for the rest of the session.
func (a *Agent) SetAPIKey(key string) bool {
	s, ok := a.llm.(llm.KeySetter)
	if ok {
		s.SetAPIKey(key)
	}
	return ok
}

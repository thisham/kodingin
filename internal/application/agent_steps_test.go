package application

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/tool"
)

// loopingLLM always asks for one more tool, so a turn ends only when the step
// cap is reached or when cancellation stops the loop.
type loopingLLM struct{ calls int }

func (l *loopingLLM) Complete(_ context.Context, _ []conversation.Message, _ []tool.Tool) (conversation.Message, llm.Usage, error) {
	l.calls++
	return conversation.Message{ToolCalls: []conversation.ToolCall{{ID: "1", Name: "step", Arguments: "{}"}}}, llm.Usage{}, nil
}

type stepTool struct{}

func (stepTool) Name() string                                         { return "step" }
func (stepTool) Description() string                                  { return "step" }
func (stepTool) Schema() json.RawMessage                              { return json.RawMessage(`{"type":"object"}`) }
func (stepTool) Dangerous() bool                                      { return false }
func (stepTool) Run(context.Context, json.RawMessage) (string, error) { return "ok", nil }

func TestAgentStepLimit(t *testing.T) {
	for _, tt := range []struct {
		name      string
		unlimited bool
		cancelAt  int // cancel the context after this many model calls; 0 = never
		wantErr   string
		wantCalls int
	}{
		{"capped", false, 0, "stopped: max steps reached", 3},
		{"capped stays bounded when cancelled late", false, 9, "stopped: max steps reached", 3},
		{"unlimited cancelled", true, 7, "", 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &loopingLLM{}
			a := NewAgent(&cancellingLLM{loopingLLM: client, after: tt.cancelAt, cancel: cancel},
				tool.NewRegistry(stepTool{}), conversation.New("sys"), 3)
			a.SetUnlimitedSteps(tt.unlimited)
			wantLabel := "3"
			if tt.unlimited {
				wantLabel = "unlimited"
			}
			if got := a.StepLabel(); got != wantLabel {
				t.Fatalf("StepLabel = %q, want %q", got, wantLabel)
			}

			err := a.Ask(ctx, "do work", &nopObs{})
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			if client.calls != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", client.calls, tt.wantCalls)
			}
		})
	}
}

// cancellingLLM cancels its context after a fixed number of calls, which is
// the only way to end an unlimited turn.
type cancellingLLM struct {
	*loopingLLM
	after  int
	cancel context.CancelFunc
}

func (c *cancellingLLM) Complete(ctx context.Context, msgs []conversation.Message, tools []tool.Tool) (conversation.Message, llm.Usage, error) {
	if err := ctx.Err(); err != nil {
		return conversation.Message{}, llm.Usage{}, err
	}
	msg, usage, err := c.loopingLLM.Complete(ctx, msgs, tools)
	if c.after > 0 && c.loopingLLM.calls >= c.after {
		// Emulate adapters that ignore ctx: cancellation must still stop the
		// loop as soon as a call returns.
		c.cancel()
	}
	return msg, usage, err
}

func TestUnlimitedTurnRespectsCancelledContext(t *testing.T) {
	client := &loopingLLM{}
	a := NewAgent(client, tool.NewRegistry(stepTool{}), conversation.New("sys"), 1)
	a.SetUnlimitedSteps(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Ask(ctx, "do work", &nopObs{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if client.calls != 0 {
		t.Fatalf("calls = %d, want 0 for a cancelled context", client.calls)
	}
}

func TestUnlimitedStepsToggle(t *testing.T) {
	a := NewAgent(&loopingLLM{}, tool.NewRegistry(stepTool{}), conversation.New("sys"), 5)
	if a.UnlimitedSteps() || a.MaxSteps() != 5 {
		t.Fatalf("initial state: unlimited=%v cap=%d", a.UnlimitedSteps(), a.MaxSteps())
	}
	a.SetUnlimitedSteps(true)
	if !a.UnlimitedSteps() || a.MaxSteps() != 5 || a.StepLabel() != "unlimited" {
		t.Fatalf("on: unlimited=%v cap=%d label=%q", a.UnlimitedSteps(), a.MaxSteps(), a.StepLabel())
	}
	a.SetUnlimitedSteps(false)
	if a.UnlimitedSteps() || a.StepLabel() != "5" {
		t.Fatalf("off: unlimited=%v label=%q", a.UnlimitedSteps(), a.StepLabel())
	}
}

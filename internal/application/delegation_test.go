package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/thisham/kodingin/internal/domain/agent"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/tool"
)

// scriptedClient returns a fixed assistant message per call and records
// concurrency so tests can prove tasks really run in parallel.
type scriptedClient struct {
	mu     sync.Mutex
	active int
	peak   int
	calls  int
	answer string
	err    error
	// waitFor holds every call at a barrier so concurrency is deterministic.
	waitFor int
	ready   chan struct{}
	once    sync.Once
}

func (c *scriptedClient) Complete(ctx context.Context, _ []conversation.Message, _ []tool.Tool) (conversation.Message, llm.Usage, error) {
	c.mu.Lock()
	c.active++
	c.calls++
	if c.active > c.peak {
		c.peak = c.active
	}
	n := c.calls
	if c.waitFor > 0 && n >= c.waitFor {
		c.once.Do(func() { close(c.ready) })
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.active--
		c.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return conversation.Message{}, llm.Usage{}, err
	}
	if c.waitFor > 0 {
		select {
		case <-c.ready:
		case <-ctx.Done():
			return conversation.Message{}, llm.Usage{}, ctx.Err()
		}
	}
	if c.err != nil {
		return conversation.Message{}, llm.Usage{}, c.err
	}
	return conversation.Message{Role: "assistant", Content: c.answer}, llm.Usage{}, nil
}

type fakeTool struct {
	name      string
	dangerous bool
}

func (t fakeTool) Name() string        { return t.name }
func (t fakeTool) Description() string { return "test tool" }
func (t fakeTool) Dangerous() bool     { return t.dangerous }
func (t fakeTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (t fakeTool) Run(context.Context, json.RawMessage) (string, error) { return "ok", nil }

func testService(c llm.Client, tools ...tool.Tool) *DelegationService {
	return NewDelegationService(c, tool.NewRegistry(tools...), "/work", func(string) string { return "child prompt" })
}

func TestDelegateValidation(t *testing.T) {
	cases := []struct {
		name  string
		tools []tool.Tool
		tasks []agent.Request
		want  string
	}{
		{"no tasks", nil, nil, "at least one task"},
		{"too many", nil, []agent.Request{{Prompt: "a"}, {Prompt: "b"}, {Prompt: "c"}, {Prompt: "d"}, {Prompt: "e"}}, "too many tasks"},
		{"blank prompt", nil, []agent.Request{{Prompt: "  "}}, "task prompt is required"},
		{"dangerous tool", []tool.Tool{fakeTool{name: "run_shell", dangerous: true}}, []agent.Request{{Prompt: "a"}}, "read-only tools"},
		{"recursive tool", []tool.Tool{fakeTool{name: "delegate_task"}}, []agent.Request{{Prompt: "a"}}, "read-only tools"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := testService(&scriptedClient{answer: "ok"}, tt.tools...).Delegate(context.Background(), tt.tasks)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestDelegateNoConfig(t *testing.T) {
	var s *DelegationService
	_, err := s.Delegate(context.Background(), []agent.Request{{Prompt: "a"}})
	if !errors.Is(err, agent.ErrNoDelegator) {
		t.Fatalf("want ErrNoDelegator, got %v", err)
	}
}

func TestDelegateRunsChildrenInParallel(t *testing.T) {
	c := &scriptedClient{answer: "child answer", waitFor: 3, ready: make(chan struct{})}
	s := testService(c, fakeTool{name: "read_file"})
	tasks := []agent.Request{
		{Label: "first", Prompt: "inspect a"},
		{Label: "second", Prompt: "inspect b"},
		{Label: "third", Prompt: "inspect c"},
	}
	reports, err := s.Delegate(context.Background(), tasks)
	if err != nil {
		t.Fatal(err)
	}
	if c.peak != 3 {
		t.Fatalf("children did not overlap: peak concurrency %d, want 3", c.peak)
	}
	if len(reports) != len(tasks) {
		t.Fatalf("got %d reports, want %d", len(reports), len(tasks))
	}
	for i, r := range reports {
		if r.Label != tasks[i].Label || r.Answer != "child answer" || r.Error != "" || r.Steps != 1 {
			t.Fatalf("report %d = %+v", i, r)
		}
	}
	text := FormatReports(reports)
	for _, want := range []string{"## first", "## second", "## third", "child answer", "steps: 1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("formatted report missing %q: %s", want, text)
		}
	}
}

func TestDelegateCapturesChildFailure(t *testing.T) {
	c := &scriptedClient{err: errors.New("gateway down")}
	reports, err := testService(c).Delegate(context.Background(), []agent.Request{{Label: "bad", Prompt: "go"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 || !strings.Contains(reports[0].Error, "gateway down") {
		t.Fatalf("child failure not captured: %+v", reports)
	}
	if got := FormatReports(reports); !strings.Contains(got, "error: gateway down") {
		t.Fatalf("unexpected report: %s", got)
	}
}

func TestDelegateHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := testService(&scriptedClient{}).Delegate(ctx, []agent.Request{{Prompt: "go"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestFormatReportsTruncates(t *testing.T) {
	text := FormatReports([]agent.Report{{Label: "big", Answer: strings.Repeat("x", maxDelegatedChars+100)}})
	if len(text) > maxDelegatedChars+200 {
		t.Fatalf("report not bounded: %d bytes", len(text))
	}
	if !strings.Contains(text, "truncated") {
		t.Fatalf("missing truncation marker: %s", fmt.Sprint(len(text)))
	}
}

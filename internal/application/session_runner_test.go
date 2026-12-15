package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/session"
	"github.com/thisham/kodingin/internal/domain/tool"
)

func TestValidSessionID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"20261210-120000-ab12cd", true},
		{"abc", true},
		{"", false},
		{"../etc/passwd", false},
		{"a/b", false},
		{"a_b", false},
		{strings.Repeat("a", 65), false},
	}
	for _, tt := range cases {
		t.Run(fmt.Sprintf("%q", tt.id), func(t *testing.T) {
			if got := validSessionID(tt.id); got != tt.want {
				t.Fatalf("validSessionID(%q) = %v, want %v", tt.id, got, tt.want)
			}
		})
	}
}

// runnerClient lets a test control what one model call returns or blocks on.
type runnerClient struct {
	mu       sync.Mutex
	calls    int
	complete func(ctx context.Context, n int) (conversation.Message, llm.Usage, error)
}

func (c *runnerClient) Complete(ctx context.Context, _ []conversation.Message, _ []tool.Tool) (conversation.Message, llm.Usage, error) {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()
	if c.complete != nil {
		return c.complete(ctx, n)
	}
	return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{PromptTokens: 10, CompletionTokens: 2}, nil
}

func (c *runnerClient) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type runnerFactory struct {
	mu     sync.Mutex
	built  []domain.StartRequest
	client *runnerClient
	root   string
	build  func(req domain.StartRequest) (*Agent, error)
}

func (f *runnerFactory) Build(req domain.StartRequest) (*Agent, error) {
	f.mu.Lock()
	f.built = append(f.built, req)
	f.mu.Unlock()
	if f.build != nil {
		return f.build(req)
	}
	return NewAgent(f.client, tool.NewRegistry(), conversation.New("sys"), 5), nil
}

func (f *runnerFactory) requests() []domain.StartRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.StartRequest(nil), f.built...)
}

type memorySaver struct {
	mu    sync.Mutex
	saved []session.Session
	err   error
}

func (m *memorySaver) Save(_ context.Context, s session.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.saved = append(m.saved, s)
	return nil
}

func (m *memorySaver) all() []session.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]session.Session(nil), m.saved...)
}

// waitStatus polls until a run reaches one of want (or fails after 2s).
func waitStatus(t *testing.T, r *SessionRunner, id string, want ...domain.Status) domain.Run {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		run, err := r.Status(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if run.Status == w {
				return run
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, _ := r.Status(id)
	t.Fatalf("run %s stuck in %s, wanted %v", id, run.Status, want)
	return run
}

func collectEvents(ch <-chan domain.Event, until domain.EventKind, timeout time.Duration) []domain.Event {
	var out []domain.Event
	deadline := time.After(timeout)
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, e)
			if e.Kind == until {
				return out
			}
		case <-deadline:
			return out
		}
	}
}

func TestStartValidation(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{}}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	cases := []struct {
		name string
		req  domain.StartRequest
		want error
	}{
		{"blank prompt", domain.StartRequest{Prompt: "  "}, domain.ErrInvalidRun},
		{"bad session id", domain.StartRequest{Prompt: "go", SessionID: "../evil"}, domain.ErrInvalidRun},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := r.Start(context.Background(), tt.req)
			if !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
		})
	}
	if len(f.requests()) != 0 {
		t.Fatal("factory must not be called for invalid requests")
	}
}

func TestStartCompletesAndSaves(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{}}
	saver := &memorySaver{}
	r := NewSessionRunner(f, saver, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	run := waitStatus(t, r, id, domain.StatusCompleted)
	if run.PromptIn != 10 || run.CompletionOut != 2 {
		t.Fatalf("usage not recorded: %+v", run)
	}
	if reqs := f.requests(); len(reqs) != 1 || reqs[0].Workdir != "/work" {
		t.Fatalf("factory got %+v", reqs)
	}
	saved := saver.all()
	if len(saved) != 1 || saved[0].ID == "" || saved[0].Workdir != "/work" || saved[0].Model != "test" {
		t.Fatalf("unexpected saved session: %+v", saved)
	}
	if saved[0].Title != "inspect" {
		t.Fatalf("unexpected title %q", saved[0].Title)
	}
}

func TestSubscribeReplaysAndCloses(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{}}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	// Late subscriber still gets the whole journal.
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	events := collectEvents(ch, domain.EventStatus, time.Second)
	kinds := map[domain.EventKind]bool{}
	for _, e := range events {
		kinds[e.Kind] = true
		if e.At.IsZero() {
			t.Fatal("event missing timestamp")
		}
	}
	for _, want := range []domain.EventKind{domain.EventAssistantText, domain.EventUsage, domain.EventStatus} {
		if !kinds[want] {
			t.Fatalf("missing %s event in %v", want, kinds)
		}
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("channel should be closed after run finishes")
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber channel was not closed")
	}
}

func TestCancelStopsRun(t *testing.T) {
	entered := make(chan struct{})
	f := &runnerFactory{client: &runnerClient{complete: func(ctx context.Context, _ int) (conversation.Message, llm.Usage, error) {
		close(entered)
		<-ctx.Done()
		return conversation.Message{}, llm.Usage{}, ctx.Err()
	}}}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	if run := waitStatus(t, r, id, domain.StatusCancelled); run.Error == "" {
		t.Fatal("cancelled run should report its error")
	}
	if err := r.Cancel("missing"); !errors.Is(err, domain.ErrRunNotFound) {
		t.Fatalf("want ErrRunNotFound, got %v", err)
	}
}

func TestConcurrencyCap(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{complete: func(ctx context.Context, _ int) (conversation.Message, llm.Usage, error) {
		<-ctx.Done()
		return conversation.Message{}, llm.Usage{}, ctx.Err()
	}}}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	r.maxRuns = 2
	var ids []string
	for i := 0; i < 2; i++ {
		id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"}); !errors.Is(err, domain.ErrTooManyRuns) {
		t.Fatalf("want ErrTooManyRuns, got %v", err)
	}
	for _, id := range ids {
		if err := r.Cancel(id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		waitStatus(t, r, id, domain.StatusCancelled)
	}
	if _, err := r.Start(context.Background(), domain.StartRequest{Prompt: "again"}); err != nil {
		t.Fatalf("slot not released: %v", err)
	}
}

func TestApprovalGatesDangerousTool(t *testing.T) {
	call := conversation.ToolCall{ID: "call-1", Name: "write_file", Arguments: `{"path":"a.go"}`}
	client := &runnerClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n == 1 {
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "wrote"}, llm.Usage{}, nil
	}}
	f := &runnerFactory{client: client}
	f.build = func(domain.StartRequest) (*Agent, error) {
		return NewAgent(client, tool.NewRegistry(dangerousTool{call.Name}), conversation.New("sys"), 5), nil
	}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "write"})
	if err != nil {
		t.Fatal(err)
	}
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	events := collectEvents(ch, domain.EventApprovalRequest, time.Second)
	found := false
	for _, e := range events {
		if e.Kind == domain.EventApprovalRequest && e.Call != nil && e.Call.ID == "call-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no approval request in %+v", events)
	}
	if err := r.Approve(id, domain.Approval{CallID: "unknown", Allow: true}); !errors.Is(err, domain.ErrApprovalClosed) {
		t.Fatalf("want ErrApprovalClosed, got %v", err)
	}
	if err := r.Approve(id, domain.Approval{CallID: "call-1", Allow: true}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	if f.client.callCount() != 2 {
		t.Fatalf("model calls = %d, want 2", f.client.callCount())
	}
}

func TestApprovalDefaultDenyOnCancel(t *testing.T) {
	call := conversation.ToolCall{ID: "c1", Name: "write_file", Arguments: `{}`}
	client := &runnerClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n == 1 {
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "should still finish"}, llm.Usage{}, nil
	}}
	f := &runnerFactory{client: client}
	f.build = func(domain.StartRequest) (*Agent, error) {
		return NewAgent(client, tool.NewRegistry(dangerousTool{call.Name}), conversation.New("sys"), 5), nil
	}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "write"})
	if err != nil {
		t.Fatal(err)
	}
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	collectEvents(ch, domain.EventApprovalRequest, time.Second)
	if err := r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCancelled)
	if err := r.Approve(id, domain.Approval{CallID: "c1", Allow: true}); !errors.Is(err, domain.ErrApprovalClosed) {
		t.Fatalf("pending approval not cleaned up: %v", err)
	}
}

func TestAutoApproveSkipsGate(t *testing.T) {
	call := conversation.ToolCall{ID: "c1", Name: "write_file", Arguments: `{}`}
	client := &runnerClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n == 1 {
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	f := &runnerFactory{client: client}
	f.build = func(domain.StartRequest) (*Agent, error) {
		return NewAgent(client, tool.NewRegistry(dangerousTool{call.Name}), conversation.New("sys"), 5), nil
	}
	r := NewSessionRunner(f, nil, "test", "/work", true)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "write"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	ch, cleanup, _ := r.Subscribe(context.Background(), id)
	defer cleanup()
	for _, e := range collectEvents(ch, domain.EventStatus, time.Second) {
		if e.Kind == domain.EventApprovalRequest {
			t.Fatal("auto-approve must not publish approval requests")
		}
	}
}

func TestSessionSaveFailureIsReported(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{}}
	r := NewSessionRunner(f, &memorySaver{err: errors.New("disk full")}, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	ch, cleanup, _ := r.Subscribe(context.Background(), id)
	defer cleanup()
	for _, e := range collectEvents(ch, domain.EventStatus, time.Second) {
		if e.Kind == domain.EventSessionSaveError && strings.Contains(e.Err, "disk full") {
			return
		}
	}
	t.Fatal("session save error not published")
}

func TestSubscriberLimit(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{complete: func(ctx context.Context, _ int) (conversation.Message, llm.Usage, error) {
		<-ctx.Done()
		return conversation.Message{}, llm.Usage{}, ctx.Err()
	}}}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	var cleanups []func()
	for i := 0; i < MaxRemoteSubscribers; i++ {
		_, cleanup, err := r.Subscribe(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		cleanups = append(cleanups, cleanup)
	}
	if _, _, err := r.Subscribe(context.Background(), id); err == nil {
		t.Fatal("expected subscriber limit error")
	}
	for _, c := range cleanups {
		c()
	}
	_ = r.Cancel(id)
}

func TestEventPayloadsBounded(t *testing.T) {
	f := &runnerFactory{client: &runnerClient{complete: func(_ context.Context, _ int) (conversation.Message, llm.Usage, error) {
		return conversation.Message{Role: "assistant", Content: strings.Repeat("x", remoteEventChars+500)}, llm.Usage{}, nil
	}}}
	r := NewSessionRunner(f, nil, "test", "/work", false)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	ch, cleanup, _ := r.Subscribe(context.Background(), id)
	defer cleanup()
	for _, e := range collectEvents(ch, domain.EventStatus, time.Second) {
		if e.Kind == domain.EventAssistantText && !strings.Contains(e.Text, "truncated") {
			t.Fatal("assistant text not truncated")
		}
	}
}

type dangerousTool struct{ name string }

func (t dangerousTool) Name() string            { return t.name }
func (t dangerousTool) Description() string     { return "test" }
func (t dangerousTool) Dangerous() bool         { return true }
func (t dangerousTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t dangerousTool) Run(context.Context, json.RawMessage) (string, error) {
	return "ok", nil
}

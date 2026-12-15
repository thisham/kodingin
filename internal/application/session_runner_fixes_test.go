package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/tool"
)

type noopTool struct{}

func (noopTool) Name() string            { return "write_file" }
func (noopTool) Description() string     { return "test" }
func (noopTool) Dangerous() bool         { return false }
func (noopTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (noopTool) Run(context.Context, json.RawMessage) (string, error) {
	return "ok", nil
}

// stepsRunner runs steps tool calls, then answers "done".
func stepsRunner(steps int) *SessionRunner {
	client := &runnerClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n <= steps {
			call := conversation.ToolCall{ID: fmt.Sprint(n), Name: "write_file", Arguments: `{}`}
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	f := &runnerFactory{client: client, build: func(domain.StartRequest) (*Agent, error) {
		return NewAgent(client, tool.NewRegistry(noopTool{}), conversation.New("sys"), 100), nil
	}}
	return NewSessionRunner(f, &memorySaver{}, "test", "/work", true)
}

func TestLongReplayIsComplete(t *testing.T) {
	r := stepsRunner(60) // 60 steps x 2 events: well past the live buffer
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "many"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	var all []domain.Event
	for e := range ch { // must terminate: the channel is closed after the replay
		all = append(all, e)
	}
	if len(all) <= remoteEventBuffer || all[len(all)-1].Kind != domain.EventStatus {
		t.Fatalf("replayed %d events, last %v", len(all), all[len(all)-1].Kind)
	}
}

func TestLiveSubscriberSeesFinalEvents(t *testing.T) {
	release := make(chan struct{})
	client := &runnerClient{complete: func(ctx context.Context, _ int) (conversation.Message, llm.Usage, error) {
		<-release
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	f := &runnerFactory{client: client, build: func(domain.StartRequest) (*Agent, error) {
		return NewAgent(client, tool.NewRegistry(), conversation.New("sys"), 5), nil
	}}
	r := NewSessionRunner(f, &memorySaver{}, "test", "/work", true)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	close(release)
	var kinds []domain.EventKind
	for e := range ch {
		kinds = append(kinds, e.Kind)
	}
	saved := false
	for _, k := range kinds {
		saved = saved || k == domain.EventSessionSaved
	}
	if !saved || kinds[len(kinds)-1] != domain.EventStatus {
		t.Fatalf("live events = %v", kinds)
	}
}

func TestFinishedRunsAreEvicted(t *testing.T) {
	r := stepsRunner(0)
	var mu sync.Mutex
	clock := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	r.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	var ids []string
	for i := 0; i < remoteMaxFinished+3; i++ {
		id, err := r.Start(context.Background(), domain.StartRequest{Prompt: fmt.Sprint("p", i)})
		if err != nil {
			t.Fatal(err)
		}
		waitStatus(t, r, id, domain.StatusCompleted)
		ids = append(ids, id)
		advance(time.Second)
	}
	// Eviction runs on the next Start.
	last, err := r.Start(context.Background(), domain.StartRequest{Prompt: "last"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, last, domain.StatusCompleted)
	for _, id := range ids[:3] { // 35 finished, 32 kept
		if _, err := r.Status(id); !errors.Is(err, domain.ErrRunNotFound) {
			t.Fatalf("run %s should be evicted, got %v", id, err)
		}
	}
	if _, err := r.Status(ids[len(ids)-1]); err != nil {
		t.Fatalf("newest finished run evicted: %v", err)
	}
	advance(remoteFinishedTTL + time.Minute)
	if _, err := r.Start(context.Background(), domain.StartRequest{Prompt: "after"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Status(ids[len(ids)-1]); !errors.Is(err, domain.ErrRunNotFound) {
		t.Fatalf("expired run kept: %v", err)
	}
}

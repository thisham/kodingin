package application

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/tool"
)

// oneWritePerRun makes every run do exactly one write_file call, then answer:
// odd model calls write (call id "c<n>"), even ones finish.
func oneWritePerRun(autoApprove bool) *SessionRunner {
	files := &memFiles{files: map[string]string{}}
	client := &runnerClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n%2 == 1 {
			call := conversation.ToolCall{ID: fmt.Sprint("c", n), Name: "write_file", Arguments: fmt.Sprintf(`{"path":"f%d","content":"x"}`, n)}
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	f := &runnerFactory{client: client, build: func(domain.StartRequest) (*Agent, error) {
		reg := tool.NewRegistry(memWriteTool{"write_file", files})
		return NewAgent(client, reg, conversation.New("sys"), 10), nil
	}}
	return NewSessionRunner(f, &memorySaver{}, "test", "/work", autoApprove)
}

func startAndWatch(t *testing.T, r *SessionRunner, sessionID string) (string, <-chan domain.Event) {
	t.Helper()
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go", SessionID: sessionID})
	if err != nil {
		t.Fatal(err)
	}
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return id, ch
}

func kinds(evs []domain.Event) map[domain.EventKind]int {
	m := map[domain.EventKind]int{}
	for _, e := range evs {
		m[e.Kind]++
	}
	return m
}

func TestAlwaysAllowCarriesToFollowUpsUntilTurnedOff(t *testing.T) {
	r := oneWritePerRun(false)

	// Run 1: answer the first approval with "always".
	id1, ch1 := startAndWatch(t, r, "")
	collectEvents(ch1, domain.EventApprovalRequest, time.Second)
	if err := r.Approve(id1, domain.Approval{CallID: "c1", Allow: true, Always: true}); err != nil {
		t.Fatal(err)
	}
	run1 := waitStatus(t, r, id1, domain.StatusCompleted)
	if !run1.AutoApprove || run1.SessionID == "" {
		t.Fatalf("run 1 = %+v", run1)
	}
	ev1 := collectEvents(ch1, domain.EventStatus, time.Second)
	var sawAuto bool
	for _, e := range ev1 {
		sawAuto = sawAuto || (e.Kind == domain.EventAutoApprove && e.Allow)
	}
	if !sawAuto {
		t.Fatalf("no auto_approve event in %v", kinds(ev1))
	}

	// Run 2, same session: the write runs without asking.
	id2, ch2 := startAndWatch(t, r, run1.SessionID)
	run2 := waitStatus(t, r, id2, domain.StatusCompleted)
	ev2 := collectEvents(ch2, domain.EventStatus, time.Second)
	if !run2.AutoApprove || kinds(ev2)[domain.EventApprovalRequest] != 0 || kinds(ev2)[domain.EventToolResult] != 1 {
		t.Fatalf("follow-up asked or did not run: auto=%v events=%v", run2.AutoApprove, kinds(ev2))
	}

	// A new session is not affected.
	id3, ch3 := startAndWatch(t, r, "")
	collectEvents(ch3, domain.EventApprovalRequest, time.Second)
	if err := r.Approve(id3, domain.Approval{CallID: "c5", Allow: false}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id3, domain.StatusCompleted)

	// Turned off: the next follow-up asks again.
	if run, err := r.SetAutoApprove(id2, false); err != nil || run.AutoApprove {
		t.Fatalf("turn off: %+v %v", run, err)
	}
	id4, ch4 := startAndWatch(t, r, run1.SessionID)
	evs := collectEvents(ch4, domain.EventApprovalRequest, time.Second)
	if evs[len(evs)-1].Kind != domain.EventApprovalRequest {
		t.Fatalf("follow-up after turning off did not ask: %v", kinds(evs))
	}
	if err := r.Approve(id4, domain.Approval{CallID: "c7", Allow: true}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, id4, domain.StatusCompleted)
}

func TestTurningOnReleasesWaitingApproval(t *testing.T) {
	r := oneWritePerRun(false)
	id, ch := startAndWatch(t, r, "")
	collectEvents(ch, domain.EventApprovalRequest, time.Second)
	if _, err := r.SetAutoApprove(id, true); err != nil {
		t.Fatal(err)
	}
	evs := collectEvents(ch, domain.EventApprovalClosed, time.Second)
	last := evs[len(evs)-1]
	if last.Kind != domain.EventApprovalClosed || !last.Allow {
		t.Fatalf("waiting approval not released: %+v", last)
	}
	waitStatus(t, r, id, domain.StatusCompleted)
	if err := r.Approve(id, domain.Approval{CallID: "c1", Allow: true}); !errors.Is(err, domain.ErrApprovalClosed) {
		t.Fatalf("late answer: %v", err)
	}
}

func TestServerWideYesCannotBeTurnedOff(t *testing.T) {
	r := oneWritePerRun(true)
	id, _ := startAndWatch(t, r, "")
	waitStatus(t, r, id, domain.StatusCompleted)
	if _, err := r.SetAutoApprove(id, false); !errors.Is(err, domain.ErrInvalidRun) {
		t.Fatalf("got %v", err)
	}
}

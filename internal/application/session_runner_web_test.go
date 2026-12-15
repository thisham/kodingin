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
	"github.com/thisham/kodingin/internal/domain/history"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/tool"
	"github.com/thisham/kodingin/internal/domain/usage"
)

// memFiles is an in-memory WorkspaceFiles; writeTool mutates it.
type memFiles struct {
	mu    sync.Mutex
	files map[string]string
}

func (m *memFiles) Rel(p string) (string, error) {
	if strings.HasPrefix(p, "..") || strings.HasPrefix(p, "/") {
		return "", errors.New("outside")
	}
	return strings.TrimPrefix(p, "./"), nil
}

func (m *memFiles) ReadFile(rel string, max int64) ([]byte, bool, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.files[rel]
	if !ok {
		return nil, false, false, nil
	}
	if int64(len(s)) > max {
		return []byte(s[:max]), true, true, nil
	}
	return []byte(s), true, false, nil
}

type memWriteTool struct {
	name  string
	files *memFiles
}

func (t memWriteTool) Name() string            { return t.name }
func (t memWriteTool) Description() string     { return "test" }
func (t memWriteTool) Dangerous() bool         { return true }
func (t memWriteTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t memWriteTool) Run(_ context.Context, raw json.RawMessage) (string, error) {
	var a struct{ Path, Content string }
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	rel, err := t.files.Rel(a.Path)
	if err != nil {
		return "", err
	}
	t.files.mu.Lock()
	t.files.files[rel] += a.Content
	t.files.mu.Unlock()
	return "ok", nil
}

type memUsage struct {
	mu   sync.Mutex
	recs []usage.Record
}

func (m *memUsage) Append(_ context.Context, r usage.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs = append(m.recs, r)
	return nil
}

// scriptedRunner runs the given tool calls one per model step, then answers.
func scriptedRunner(t *testing.T, files *memFiles, autoApprove bool, calls ...conversation.ToolCall) *SessionRunner {
	t.Helper()
	client := &runnerClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		u := llm.Usage{Model: "m1", PromptTokens: 7, CachedTokens: 3, CompletionTokens: 1}
		if n <= len(calls) {
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{calls[n-1]}}, u, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, u, nil
	}}
	f := &runnerFactory{client: client, build: func(domain.StartRequest) (*Agent, error) {
		reg := tool.NewRegistry(memWriteTool{"write_file", files}, memWriteTool{"edit_file", files})
		return NewAgent(client, reg, conversation.New("sys"), 100), nil
	}}
	r := NewSessionRunner(f, &memorySaver{}, "test", "/work", autoApprove)
	r.SetWorkspace(files)
	return r
}

func TestFileChangesAndDiff(t *testing.T) {
	files := &memFiles{files: map[string]string{"old.go": "package a\n"}}
	r := scriptedRunner(t, files, true,
		conversation.ToolCall{ID: "1", Name: "write_file", Arguments: `{"path":"old.go","content":"// more\n"}`},
		conversation.ToolCall{ID: "2", Name: "write_file", Arguments: `{"path":"new.go","content":"package b\n"}`},
		conversation.ToolCall{ID: "3", Name: "edit_file", Arguments: `{"path":"./old.go","content":"// again\n"}`},
		conversation.ToolCall{ID: "4", Name: "write_file", Arguments: `{"path":"../escape","content":"x"}`},
	)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "write"})
	if err != nil {
		t.Fatal(err)
	}
	run := waitStatus(t, r, id, domain.StatusCompleted)
	if run.FilesChanged != 2 {
		t.Fatalf("FilesChanged = %d, want 2", run.FilesChanged)
	}
	changes, err := r.Changes(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 || changes[0].Path != "old.go" || changes[0].Created || changes[1].Path != "new.go" || !changes[1].Created {
		t.Fatalf("changes = %+v", changes)
	}
	d, err := r.Diff(id, "old.go")
	if err != nil {
		t.Fatal(err)
	}
	if d.Before != "package a\n" || d.After != "package a\n// more\n// again\n" || !d.ExistedBefore || !d.Exists {
		t.Fatalf("diff = %+v", d)
	}
	if _, err := r.Diff(id, "untouched.go"); !errors.Is(err, domain.ErrFileNotChanged) {
		t.Fatalf("untouched diff err = %v", err)
	}
	if _, err := r.Diff(id, "../escape"); !errors.Is(err, domain.ErrInvalidRun) {
		t.Fatalf("escaping diff err = %v", err)
	}

	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	n := 0
	for e := range ch {
		if e.Kind == domain.EventFileChanged {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("file_changed events = %d, want 2", n)
	}
}

func TestRunMetadataAndUsageRecording(t *testing.T) {
	files := &memFiles{files: map[string]string{}}
	r := scriptedRunner(t, files, true)
	rec := &memUsage{}
	r.SetUsageRecorder(rec)
	hist := &memHistory{}
	r.SetHistoryRecorder(hist)
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "  explain\n\nthe   code  "})
	if err != nil {
		t.Fatal(err)
	}
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	var kinds []domain.EventKind
	for e := range ch {
		kinds = append(kinds, e.Kind)
	}
	// A live subscriber sees the save and the terminal status before close.
	if len(kinds) < 2 || kinds[len(kinds)-1] != domain.EventStatus {
		t.Fatalf("live events end with %v, want status last", kinds)
	}
	run, _ := r.Status(id)
	if run.Prompt != "explain the code" || run.SessionID == "" || run.Finished.IsZero() {
		t.Fatalf("run = %+v", run)
	}
	hist.mu.Lock()
	if len(hist.entries) != 1 || hist.entries[0].Prompt != "explain\n\nthe   code" || hist.entries[0].Workdir != "/work" {
		t.Errorf("history = %+v", hist.entries)
	}
	hist.mu.Unlock()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.recs) != 1 || rec.recs[0].Model != "m1" || rec.recs[0].Prompt != 7 || rec.recs[0].Cached != 3 {
		t.Fatalf("usage records = %+v", rec.recs)
	}
}

func TestApprovalDeadlineAndClosedEvent(t *testing.T) {
	files := &memFiles{files: map[string]string{}}
	r := scriptedRunner(t, files, false,
		conversation.ToolCall{ID: "c1", Name: "write_file", Arguments: `{"path":"a.go","content":"x"}`})
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	id, err := r.Start(context.Background(), domain.StartRequest{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	ch, cleanup, err := r.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	evs := collectEvents(ch, domain.EventApprovalRequest, time.Second)
	req := evs[len(evs)-1]
	if req.Kind != domain.EventApprovalRequest || !req.Deadline.Equal(now.Add(remoteApprovalWait)) {
		t.Fatalf("approval request = %+v", req)
	}
	if run, _ := r.Status(id); run.PendingApprovals != 1 {
		t.Fatalf("pending = %d, want 1", run.PendingApprovals)
	}
	if err := r.Approve(id, domain.Approval{CallID: "c1", Allow: true}); err != nil {
		t.Fatal(err)
	}
	closed := collectEvents(ch, domain.EventApprovalClosed, time.Second)
	last := closed[len(closed)-1]
	if last.Kind != domain.EventApprovalClosed || !last.Allow || last.Call == nil || last.Call.ID != "c1" {
		t.Fatalf("closed event = %+v", last)
	}
	run := waitStatus(t, r, id, domain.StatusCompleted)
	if run.PendingApprovals != 0 {
		t.Fatalf("pending after = %d", run.PendingApprovals)
	}
}

func TestSubscribeAfterAndLongReplay(t *testing.T) {
	var calls []conversation.ToolCall
	for i := 0; i < 60; i++ { // 60 steps x 3 events: well past the live buffer
		calls = append(calls, conversation.ToolCall{ID: fmt.Sprint(i), Name: "write_file", Arguments: fmt.Sprintf(`{"path":"f%d","content":"x"}`, i)})
	}
	files := &memFiles{files: map[string]string{}}
	r := scriptedRunner(t, files, true, calls...)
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
	for e := range ch {
		all = append(all, e)
	}
	for i, e := range all {
		if e.Seq != i {
			t.Fatalf("event %d has Seq %d", i, e.Seq)
		}
	}
	if len(all) <= remoteEventBuffer || all[len(all)-1].Kind != domain.EventStatus {
		t.Fatalf("replayed %d events, last %v", len(all), all[len(all)-1].Kind)
	}
	ch2, cleanup2, err := r.SubscribeAfter(context.Background(), id, len(all)-3)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	var tail []domain.Event
	for e := range ch2 {
		tail = append(tail, e)
	}
	if len(tail) != 2 || tail[0].Seq != len(all)-2 {
		t.Fatalf("tail = %d events starting %d", len(tail), tail[0].Seq)
	}
}

func TestRetentionAndList(t *testing.T) {
	files := &memFiles{files: map[string]string{}}
	r := scriptedRunner(t, files, true)
	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := base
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
	list := r.List(0)
	if len(list) != remoteMaxFinished {
		t.Fatalf("listed %d runs, want %d", len(list), remoteMaxFinished)
	}
	if list[0].ID != ids[len(ids)-1] {
		t.Fatalf("newest first: got %s want %s", list[0].ID, ids[len(ids)-1])
	}
	if _, err := r.Status(ids[0]); !errors.Is(err, domain.ErrRunNotFound) {
		t.Fatalf("oldest run should be evicted, got %v", err)
	}
	if got := r.List(5); len(got) != 5 {
		t.Fatalf("limit: got %d", len(got))
	}
	advance(remoteFinishedTTL + time.Minute)
	if got := r.List(0); len(got) != 0 {
		t.Fatalf("expired runs still listed: %d", len(got))
	}
}

type memHistory struct {
	mu      sync.Mutex
	entries []history.Entry
}

func (m *memHistory) Append(_ context.Context, e history.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, e)
	return nil
}

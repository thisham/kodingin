package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/session"
)

const (
	// MaxRemoteRuns bounds live runs in one server process.
	MaxRemoteRuns = 4
	// MaxRemoteSubscribers bounds concurrent event stream consumers.
	MaxRemoteSubscribers = 4
	remoteEventBuffer    = 64
	remoteEventChars     = 20_000
	remoteApprovalWait   = 2 * time.Minute
	// Finished runs are kept for status and replay, bounded in count and age.
	remoteMaxFinished = 32
	remoteFinishedTTL = time.Hour
)

// AgentFactory builds the isolated agent for one run. The composition root
// owns the sandbox, client and registry so the runner stays free of IO.
type AgentFactory interface {
	Build(req remote.StartRequest) (*Agent, error)
}

// SessionSaver persists the conversation of a finished run.
type SessionSaver interface {
	Save(ctx context.Context, s session.Session) error
}

type liveRun struct {
	mu      sync.Mutex
	run     remote.Run
	cancel  context.CancelFunc
	events  []remote.Event
	subs    map[int]chan remote.Event
	nextSub int
	waiting map[string]chan bool
	done    bool
	runCtx  context.Context
}

// SessionRunner is the use case behind the remote delivery adapter. It starts,
// observes, gates approvals for and cancels independent agent turns. It holds
// no HTTP types; the adapter implements the transport.
type SessionRunner struct {
	mu       sync.Mutex
	factory  AgentFactory
	sessions SessionSaver
	model    string
	workdir  string
	autoOK   bool
	maxRuns  int
	runs     map[string]*liveRun
	// now/ids are injectable for deterministic tests.
	now func() time.Time
	ids func() string
}

// NewSessionRunner wires the agent factory and optional session persistence.
func NewSessionRunner(factory AgentFactory, sessions SessionSaver, model, workdir string, autoApprove bool) *SessionRunner {
	return &SessionRunner{
		factory: factory, sessions: sessions, model: model, workdir: workdir, autoOK: autoApprove,
		maxRuns: MaxRemoteRuns, runs: make(map[string]*liveRun),
		now: time.Now,
		ids: func() string {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			return hex.EncodeToString(b)
		},
	}
}

// Start validates and launches one turn, returning its run ID immediately.
func (r *SessionRunner) Start(parent context.Context, req remote.StartRequest) (string, error) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	if err := req.Validate(); err != nil {
		return "", fmt.Errorf("%w: %v", remote.ErrInvalidRun, err)
	}
	if req.SessionID != "" && !validSessionID(req.SessionID) {
		return "", fmt.Errorf("%w: invalid session id", remote.ErrInvalidRun)
	}
	if req.Workdir == "" {
		req.Workdir = r.workdir
	}
	agent, err := r.factory.Build(req)
	if err != nil {
		return "", fmt.Errorf("build agent: %w", err)
	}

	r.mu.Lock()
	r.pruneLocked()
	active := 0
	for _, lr := range r.runs {
		if lr.run.Status == remote.StatusRunning {
			active++
		}
	}
	if active >= r.maxRuns {
		r.mu.Unlock()
		return "", fmt.Errorf("%w: %d active", remote.ErrTooManyRuns, r.maxRuns)
	}
	id := r.ids()
	lr := &liveRun{
		run:     remote.Run{ID: id, Status: remote.StatusRunning, Started: r.now()},
		subs:    make(map[int]chan remote.Event),
		waiting: make(map[string]chan bool),
	}
	r.runs[id] = lr
	r.mu.Unlock()

	ctx, cancel := context.WithCancel(parent)
	lr.mu.Lock()
	lr.cancel, lr.runCtx = cancel, ctx
	lr.mu.Unlock()
	go r.execute(ctx, cancel, lr, agent, req)
	return id, nil
}

func (r *SessionRunner) execute(ctx context.Context, cancel context.CancelFunc, lr *liveRun, agent *Agent, req remote.StartRequest) {
	defer cancel()
	obs := &runObserver{runner: r, run: lr, autoOK: r.autoOK}
	err := agent.Ask(ctx, req.Prompt, obs)
	status := remote.StatusCompleted
	errText := ""
	if err != nil {
		errText = err.Error()
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			status = remote.StatusCancelled
		} else {
			status = remote.StatusFailed
		}
	}
	// Leaving StatusRunning refuses new approvals. Publish the save and the
	// terminal status while subscribers are still attached, then close them,
	// so a live client sees the session id and the outcome.
	lr.mu.Lock()
	lr.run.Status, lr.run.Error, lr.run.Finished = status, errText, r.now()
	lr.mu.Unlock()
	r.saveSession(lr, agent, req)
	r.publish(lr, remote.Event{Kind: remote.EventStatus, Status: status, Err: errText, RunID: lr.run.ID})
	r.finish(lr)
}

func (r *SessionRunner) saveSession(lr *liveRun, agent *Agent, req remote.StartRequest) {
	if r.sessions == nil {
		return
	}
	msgs := agent.Messages()
	if len(msgs) == 0 {
		return
	}
	s := session.Session{
		ID: req.SessionID, Workdir: req.Workdir, Model: r.model,
		Title: session.TitleFrom(msgs), Created: lr.run.Started, Updated: r.now(), Messages: msgs,
	}
	if s.ID == "" {
		s.ID = session.NewID(s.Created)
	}
	if err := r.sessions.Save(context.Background(), s); err != nil {
		r.publish(lr, remote.Event{Kind: remote.EventSessionSaveError, Err: err.Error(), RunID: lr.run.ID})
		return
	}
	r.publish(lr, remote.Event{Kind: remote.EventSessionSaved, RunID: lr.run.ID, Text: s.ID})
	r.publish(lr, remote.Event{Kind: remote.EventTranscript, RunID: lr.run.ID, Messages: msgs})
}

// Status returns the current state of one run.
func (r *SessionRunner) Status(id string) (remote.Run, error) {
	r.mu.Lock()
	lr := r.runs[id]
	r.mu.Unlock()
	if lr == nil {
		return remote.Run{}, remote.ErrRunNotFound
	}
	lr.mu.Lock()
	defer lr.mu.Unlock()
	return lr.run, nil
}

// Cancel stops exactly one run's context.
func (r *SessionRunner) Cancel(id string) error {
	r.mu.Lock()
	lr := r.runs[id]
	r.mu.Unlock()
	if lr == nil {
		return remote.ErrRunNotFound
	}
	lr.mu.Lock()
	cancel, status := lr.cancel, lr.run.Status
	lr.mu.Unlock()
	if cancel != nil && status == remote.StatusRunning {
		cancel()
	}
	return nil
}

// Approve answers a pending approval request. Default-deny is enforced by the
// observer's timeout, not by this method.
func (r *SessionRunner) Approve(id string, a remote.Approval) error {
	r.mu.Lock()
	lr := r.runs[id]
	r.mu.Unlock()
	if lr == nil {
		return remote.ErrRunNotFound
	}
	lr.mu.Lock()
	ch := lr.waiting[a.CallID]
	if ch != nil {
		delete(lr.waiting, a.CallID)
	}
	lr.mu.Unlock()
	if ch == nil {
		return remote.ErrApprovalClosed
	}
	select {
	case ch <- a.Allow:
		return nil
	default:
		return remote.ErrApprovalClosed
	}
}

// Subscribe returns a channel of past and future events for one run. The
// returned cancel function must be called to release the subscriber.
func (r *SessionRunner) Subscribe(ctx context.Context, id string) (<-chan remote.Event, func(), error) {
	r.mu.Lock()
	lr := r.runs[id]
	r.mu.Unlock()
	if lr == nil {
		return nil, nil, remote.ErrRunNotFound
	}
	lr.mu.Lock()
	if len(lr.subs) >= MaxRemoteSubscribers {
		lr.mu.Unlock()
		return nil, nil, fmt.Errorf("too many subscribers (max %d)", MaxRemoteSubscribers)
	}
	// A finished run has no future events: replay its journal only.
	key := -1
	if !lr.done {
		key = lr.nextSub
		lr.nextSub++
	}
	history := append([]remote.Event(nil), lr.events...)
	// The replay must fit: a journal longer than the live buffer would
	// otherwise drop this subscriber before it reaches the live events.
	ch := make(chan remote.Event, len(history)+remoteEventBuffer)
	// Fill the replay under the lock, before registering, so a live event can
	// never overtake a replayed one. The buffer is sized to never block here.
	for _, e := range history {
		ch <- e
	}
	if key >= 0 {
		lr.subs[key] = ch
	} else {
		close(ch)
	}
	lr.mu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			lr.mu.Lock()
			if key >= 0 {
				delete(lr.subs, key)
			}
			lr.mu.Unlock()
		})
	}
	if done := ctx.Done(); done != nil {
		go func() {
			<-done
			cleanup()
		}()
	}
	return ch, cleanup, nil
}

// publish appends a bounded event to the run's journal and fans it out.
func (r *SessionRunner) publish(lr *liveRun, e remote.Event) {
	e.At = r.now()
	e.Text = truncateText(e.Text, remoteEventChars)
	e.Output = truncateText(e.Output, remoteEventChars)
	e.Err = truncateText(e.Err, remoteEventChars)
	lr.mu.Lock()
	lr.events = append(lr.events, e)
	for key, ch := range lr.subs {
		select {
		case ch <- e:
		default:
			// A slow subscriber is dropped; replay keeps disconnects lossless.
			delete(lr.subs, key)
		}
	}
	lr.mu.Unlock()
}

// finish closes all subscriber channels so streams terminate.
func (r *SessionRunner) finish(lr *liveRun) {
	lr.mu.Lock()
	lr.done = true
	for key, ch := range lr.subs {
		delete(lr.subs, key)
		close(ch)
	}
	for id, ch := range lr.waiting {
		delete(lr.waiting, id)
		select {
		case ch <- false:
		default:
		}
		close(ch)
	}
	lr.mu.Unlock()
}

// runObserver adapts the domain Observer port into ordered remote events.
type runObserver struct {
	runner *SessionRunner
	run    *liveRun
	autoOK bool
}

func (o *runObserver) OnAssistantText(text string) {
	o.runner.publish(o.run, remote.Event{Kind: remote.EventAssistantText, Text: text, RunID: o.run.run.ID})
}

func (o *runObserver) OnToolCall(call conversation.ToolCall) {
	c := call
	o.runner.publish(o.run, remote.Event{Kind: remote.EventToolCall, Call: &c, RunID: o.run.run.ID})
}

func (o *runObserver) OnToolResult(call conversation.ToolCall, out string, err error) {
	c := call
	e := remote.Event{Kind: remote.EventToolResult, Call: &c, Output: out, RunID: o.run.run.ID}
	if err != nil {
		e.Err = err.Error()
	}
	o.runner.publish(o.run, e)
}

func (o *runObserver) OnUsage(u llm.Usage) {
	cp := u
	o.run.mu.Lock()
	o.run.run.PromptIn += u.PromptTokens
	o.run.run.CompletionOut += u.CompletionTokens
	o.run.mu.Unlock()
	o.runner.publish(o.run, remote.Event{Kind: remote.EventUsage, Usage: &cp, RunID: o.run.run.ID})
}

// Approve blocks until the client answers, the run is cancelled, or the wait
// expires. Every exit path denies by default.
func (o *runObserver) Approve(call conversation.ToolCall) bool {
	if o.autoOK {
		return true
	}
	return o.runner.requestApproval(o.run, call)
}

func (r *SessionRunner) requestApproval(lr *liveRun, call conversation.ToolCall) bool {
	ch := make(chan bool, 1)
	lr.mu.Lock()
	if lr.done || lr.run.Status != remote.StatusRunning {
		lr.mu.Unlock()
		return false
	}
	if _, exists := lr.waiting[call.ID]; exists {
		lr.mu.Unlock()
		return false
	}
	lr.waiting[call.ID] = ch
	lr.mu.Unlock()

	c := call
	r.publish(lr, remote.Event{Kind: remote.EventApprovalRequest, Call: &c, RunID: lr.run.ID})

	wait := time.NewTimer(remoteApprovalWait)
	defer wait.Stop()
	lr.mu.Lock()
	runDone := lr.runCtx.Done()
	lr.mu.Unlock()
	select {
	case allow := <-ch:
		return allow
	case <-runDone:
		return false
	case <-wait.C:
		lr.mu.Lock()
		if lr.waiting[call.ID] == ch {
			delete(lr.waiting, call.ID)
		}
		lr.mu.Unlock()
		return false
	}
}

// validSessionID matches the filesystem repository's own id rule, so a remote
// id can never reach a path outside the sessions directory.
func validSessionID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '-' {
			continue
		}
		return false
	}
	return true
}

// pruneLocked drops finished runs past their age or beyond the retention
// count, oldest first. Running runs are never dropped. Caller holds r.mu.
func (r *SessionRunner) pruneLocked() {
	type fin struct {
		id string
		at time.Time
	}
	var done []fin
	cutoff := r.now().Add(-remoteFinishedTTL)
	for id, lr := range r.runs {
		lr.mu.Lock()
		finished, at := lr.run.Status != remote.StatusRunning, lr.run.Finished
		lr.mu.Unlock()
		if !finished {
			continue
		}
		if !at.IsZero() && at.Before(cutoff) {
			delete(r.runs, id)
			continue
		}
		done = append(done, fin{id, at})
	}
	if len(done) <= remoteMaxFinished {
		return
	}
	sort.Slice(done, func(i, j int) bool { return done[i].at.Before(done[j].at) })
	for _, f := range done[:len(done)-remoteMaxFinished] {
		delete(r.runs, f.id)
	}
}

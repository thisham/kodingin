package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/history"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/session"
	"github.com/thisham/kodingin/internal/domain/usage"
)

const (
	// MaxRemoteRuns bounds live runs in one server process.
	MaxRemoteRuns = 4
	// MaxRemoteSubscribers bounds concurrent event stream consumers.
	MaxRemoteSubscribers = 4
	remoteEventBuffer    = 64
	remoteEventChars     = 20_000
	remoteApprovalWait   = 2 * time.Minute
	// Finished runs are kept for listing and replay, bounded in count and age.
	remoteMaxFinished = 32
	remoteFinishedTTL = time.Hour
	// remoteFileCap bounds each side of a tracked file change.
	remoteFileCap = 1 << 20
	// remoteMaxChanges bounds the files tracked per run.
	remoteMaxChanges  = 500
	remotePromptChars = 200
	// remoteMaxAutoSessions bounds the remembered "always allow" sessions.
	remoteMaxAutoSessions = 256
)

// WorkspaceFiles reads files inside the shared -C sandbox so a run's file
// changes can be shown as diffs. The composition root implements it over the
// same sandbox the tools use; nil disables change tracking.
type WorkspaceFiles interface {
	// Rel turns a tool's path argument into a clean sandbox-relative path with
	// forward slashes, or fails for a path outside the sandbox.
	Rel(path string) (string, error)
	// ReadFile reads at most max bytes; exists is false for a missing file.
	ReadFile(rel string, max int64) (data []byte, exists, truncated bool, err error)
}

// UsageRecorder appends one model call to the shared usage log.
type UsageRecorder interface {
	Append(ctx context.Context, r usage.Record) error
}

// HistoryRecorder appends a sent prompt to the shared prompt history.
type HistoryRecorder interface {
	Append(ctx context.Context, e history.Entry) error
}

// fileChange is the snapshot of one file before the run first wrote it.
type fileChange struct {
	before             []byte
	existed, truncated bool
	written            bool
	at                 time.Time
}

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
	changes map[string]*fileChange
	order   []string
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
	// autoSessions holds the session ids the owner chose "always allow" for.
	// It lives only in memory: a restart asks again, which fails safe.
	autoSessions map[string]bool
	files        WorkspaceFiles
	usage        UsageRecorder
	history      HistoryRecorder
	// now/ids are injectable for deterministic tests.
	now func() time.Time
	ids func() string
}

// NewSessionRunner wires the agent factory and optional session persistence.
func NewSessionRunner(factory AgentFactory, sessions SessionSaver, model, workdir string, autoApprove bool) *SessionRunner {
	return &SessionRunner{
		factory: factory, sessions: sessions, model: model, workdir: workdir, autoOK: autoApprove,
		maxRuns: MaxRemoteRuns, runs: make(map[string]*liveRun), autoSessions: make(map[string]bool),
		now: time.Now,
		ids: func() string {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			return hex.EncodeToString(b)
		},
	}
}

// SetWorkspace enables file-change tracking over the run sandbox.
func (r *SessionRunner) SetWorkspace(w WorkspaceFiles) { r.files = w }

// SetUsageRecorder records every model call a run makes, so usage started
// remotely shows up in the same log as the local CLI's.
func (r *SessionRunner) SetUsageRecorder(u UsageRecorder) { r.usage = u }

// SetHistoryRecorder records every started prompt in the same history the
// local CLI's /history reads.
func (r *SessionRunner) SetHistoryRecorder(h HistoryRecorder) { r.history = h }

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
	auto := req.SessionID != "" && r.autoSessions[req.SessionID]
	id := r.ids()
	lr := &liveRun{
		run: remote.Run{
			ID: id, Status: remote.StatusRunning, Started: r.now(),
			Prompt:      truncateText(strings.Join(strings.Fields(req.Prompt), " "), remotePromptChars),
			SessionID:   req.SessionID,
			AutoApprove: auto,
		},
		subs:    make(map[int]chan remote.Event),
		waiting: make(map[string]chan bool),
		changes: make(map[string]*fileChange),
	}
	r.runs[id] = lr
	r.mu.Unlock()

	ctx, cancel := context.WithCancel(parent)
	lr.mu.Lock()
	lr.cancel, lr.runCtx = cancel, ctx
	lr.mu.Unlock()
	if r.history != nil {
		// Best effort, like the CLI: a failed append must not fail the run.
		_ = r.history.Append(context.Background(), history.Entry{Time: r.now(), Workdir: req.Workdir, Prompt: req.Prompt})
	}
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
	lr.mu.Lock()
	lr.run.SessionID = s.ID
	auto := lr.run.AutoApprove
	lr.mu.Unlock()
	r.rememberAuto(s.ID, auto)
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
	if a.Always && a.Allow {
		r.setAuto(lr, true)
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
	return r.SubscribeAfter(ctx, id, -1)
}

// SubscribeAfter is Subscribe that replays only events with Seq > after, for
// clients resuming a stream (SSE Last-Event-ID).
func (r *SessionRunner) SubscribeAfter(ctx context.Context, id string, after int) (<-chan remote.Event, func(), error) {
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
	start := after + 1
	if start < 0 {
		start = 0
	}
	if start > len(lr.events) {
		start = len(lr.events)
	}
	history := append([]remote.Event(nil), lr.events[start:]...)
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
	e.Seq = len(lr.events)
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
	o.runner.snapshot(o.run, call)
}

func (o *runObserver) OnToolResult(call conversation.ToolCall, out string, err error) {
	c := call
	e := remote.Event{Kind: remote.EventToolResult, Call: &c, Output: out, RunID: o.run.run.ID}
	if err != nil {
		e.Err = err.Error()
	}
	o.runner.publish(o.run, e)
	if err == nil {
		o.runner.recordChange(o.run, call)
	}
}

func (o *runObserver) OnUsage(u llm.Usage) {
	if rec := o.runner.usage; rec != nil {
		model := u.Model
		if model == "" {
			model = o.runner.model
		}
		// Best effort: a failed append must not fail the run.
		_ = rec.Append(context.Background(), usage.Record{
			Time: o.runner.now(), Model: model,
			Prompt: u.PromptTokens, Cached: u.CachedTokens, Completion: u.CompletionTokens,
		})
	}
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
	// Checked under the same lock setAuto uses to release waiters, so a
	// request can't slip in between "always" and the release.
	if lr.run.AutoApprove {
		lr.mu.Unlock()
		return true
	}
	lr.waiting[call.ID] = ch
	lr.run.PendingApprovals++
	lr.mu.Unlock()

	c := call
	allow := false
	defer func() {
		lr.mu.Lock()
		lr.run.PendingApprovals--
		lr.mu.Unlock()
		r.publish(lr, remote.Event{Kind: remote.EventApprovalClosed, Call: &c, Allow: allow, RunID: lr.run.ID})
	}()
	r.publish(lr, remote.Event{
		Kind: remote.EventApprovalRequest, Call: &c, RunID: lr.run.ID,
		Deadline: r.now().Add(remoteApprovalWait),
	})

	wait := time.NewTimer(remoteApprovalWait)
	defer wait.Stop()
	lr.mu.Lock()
	runDone := lr.runCtx.Done()
	lr.mu.Unlock()
	select {
	case allow = <-ch:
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

// List returns running and retained runs, newest first, at most limit.
func (r *SessionRunner) List(limit int) []remote.Run {
	r.mu.Lock()
	r.pruneLocked()
	out := make([]remote.Run, 0, len(r.runs))
	for _, lr := range r.runs {
		lr.mu.Lock()
		out = append(out, lr.run)
		lr.mu.Unlock()
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.After(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// MaxRuns is the concurrency cap, for clients showing free slots.
func (r *SessionRunner) MaxRuns() int { return r.maxRuns }

func (r *SessionRunner) lookup(id string) *liveRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[id]
}

// Changes lists the files a run wrote, in the order it first wrote them.
func (r *SessionRunner) Changes(id string) ([]remote.FileChange, error) {
	lr := r.lookup(id)
	if lr == nil {
		return nil, remote.ErrRunNotFound
	}
	lr.mu.Lock()
	defer lr.mu.Unlock()
	out := make([]remote.FileChange, 0, len(lr.order))
	for _, p := range lr.order {
		c := lr.changes[p]
		out = append(out, remote.FileChange{Path: p, Created: !c.existed, At: c.at})
	}
	return out, nil
}

// Diff returns a written file's content before the run first touched it and
// its current content in the workspace.
func (r *SessionRunner) Diff(id, path string) (remote.FileDiff, error) {
	lr := r.lookup(id)
	if lr == nil {
		return remote.FileDiff{}, remote.ErrRunNotFound
	}
	if r.files == nil {
		return remote.FileDiff{}, remote.ErrFileNotChanged
	}
	rel, err := r.files.Rel(path)
	if err != nil {
		return remote.FileDiff{}, fmt.Errorf("%w: %v", remote.ErrInvalidRun, err)
	}
	lr.mu.Lock()
	c := lr.changes[rel]
	var before []byte
	var existed, truncBefore, written bool
	if c != nil {
		before, existed, truncBefore, written = c.before, c.existed, c.truncated, c.written
	}
	lr.mu.Unlock()
	if !written {
		return remote.FileDiff{}, remote.ErrFileNotChanged
	}
	after, exists, truncAfter, err := r.files.ReadFile(rel, remoteFileCap)
	if err != nil {
		return remote.FileDiff{}, err
	}
	d := remote.FileDiff{
		Path: rel, ExistedBefore: existed, Exists: exists,
		Truncated: truncBefore || truncAfter,
		Binary:    !isText(before) || !isText(after),
	}
	if !d.Binary {
		d.Before, d.After = string(before), string(after)
	}
	return d, nil
}

func isText(b []byte) bool {
	head := b
	if len(head) > 8000 {
		head = head[:8000]
	}
	for _, c := range head {
		if c == 0 {
			return false
		}
	}
	// A cap may split a multi-byte rune at the end; ignore that tail.
	for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return utf8.Valid(b)
}

// writeTools are the tools whose "path" argument names a file they write.
var writeTools = map[string]bool{"write_file": true, "edit_file": true}

func (r *SessionRunner) toolPath(call conversation.ToolCall) (string, bool) {
	if r.files == nil || !writeTools[call.Name] {
		return "", false
	}
	var a struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(call.Arguments), &a) != nil || a.Path == "" {
		return "", false
	}
	rel, err := r.files.Rel(a.Path)
	if err != nil {
		return "", false
	}
	return rel, true
}

// snapshot keeps a file's content from before the run first writes it.
func (r *SessionRunner) snapshot(lr *liveRun, call conversation.ToolCall) {
	rel, ok := r.toolPath(call)
	if !ok {
		return
	}
	lr.mu.Lock()
	_, seen := lr.changes[rel]
	full := len(lr.changes) >= remoteMaxChanges
	lr.mu.Unlock()
	if seen || full {
		return
	}
	data, exists, trunc, err := r.files.ReadFile(rel, remoteFileCap)
	if err != nil {
		return
	}
	lr.mu.Lock()
	if _, seen := lr.changes[rel]; !seen {
		lr.changes[rel] = &fileChange{before: data, existed: exists, truncated: trunc}
	}
	lr.mu.Unlock()
}

// recordChange marks a snapshotted file as written and announces it once.
func (r *SessionRunner) recordChange(lr *liveRun, call conversation.ToolCall) {
	rel, ok := r.toolPath(call)
	if !ok {
		return
	}
	lr.mu.Lock()
	c := lr.changes[rel]
	if c == nil || c.written {
		lr.mu.Unlock()
		return
	}
	c.written, c.at = true, r.now()
	lr.order = append(lr.order, rel)
	lr.run.FilesChanged++
	fc := remote.FileChange{Path: rel, Created: !c.existed, At: c.at}
	lr.mu.Unlock()
	r.publish(lr, remote.Event{Kind: remote.EventFileChanged, File: &fc, RunID: lr.run.ID})
}

// SetAutoApprove turns "always allow" on or off for a run and its session.
// Turning it on also allows every approval the run is waiting on.
func (r *SessionRunner) SetAutoApprove(id string, on bool) (remote.Run, error) {
	lr := r.lookup(id)
	if lr == nil {
		return remote.Run{}, remote.ErrRunNotFound
	}
	if r.autoOK && !on {
		return remote.Run{}, fmt.Errorf("%w: the server runs with -yes, which approves everything", remote.ErrInvalidRun)
	}
	r.setAuto(lr, on)
	lr.mu.Lock()
	defer lr.mu.Unlock()
	return lr.run, nil
}

func (r *SessionRunner) setAuto(lr *liveRun, on bool) {
	lr.mu.Lock()
	changed := lr.run.AutoApprove != on
	lr.run.AutoApprove = on
	sid := lr.run.SessionID
	var release []chan bool
	if on {
		for callID, ch := range lr.waiting {
			delete(lr.waiting, callID)
			release = append(release, ch)
		}
	}
	lr.mu.Unlock()
	for _, ch := range release {
		select {
		case ch <- true:
		default:
		}
	}
	r.rememberAuto(sid, on)
	if changed {
		r.publish(lr, remote.Event{Kind: remote.EventAutoApprove, Allow: on, RunID: lr.run.ID})
	}
}

// rememberAuto records the session's choice so follow-ups inherit it.
func (r *SessionRunner) rememberAuto(sessionID string, on bool) {
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !on {
		delete(r.autoSessions, sessionID)
		return
	}
	if !r.autoSessions[sessionID] && len(r.autoSessions) >= remoteMaxAutoSessions {
		// Forgetting one only means being asked again.
		for k := range r.autoSessions {
			delete(r.autoSessions, k)
			break
		}
	}
	r.autoSessions[sessionID] = true
}

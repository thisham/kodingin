// Package remote delivers the SessionRunner use case over HTTP + SSE.
// It is a transport adapter: it knows nothing about tool implementations,
// the LLM client or the session store.
package remote

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/credit"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
)

const maxPromptChars = 100_000

// errBadRequest marks handler-level input errors so fail() can distinguish
// them from internal failures without knowing their text.
var errBadRequest = errors.New("bad request")

// Handler is an http.Handler for the v1 remote-run API and, when Web is set,
// the browser client that uses it.
type Handler struct {
	Runner *application.SessionRunner
	Token  string
	Mux    *http.ServeMux
	root   context.Context

	// Optional read-only ports and settings, set by the composition root
	// before serving. Nil ports make their endpoints answer 404.
	Info     Info
	Sessions SessionStore
	History  HistoryStore
	Usage    UsageStore
	Credit   credit.Reader
	Files    Files
	// Web is the static client served at "/" without the token; nil serves
	// nothing outside /v1 (every other path then needs the token, as before).
	Web fs.FS
	// Guard adds an IP allowlist and failed-auth lockout; nil disables both.
	Guard *Guard

	previewKey []byte
	credit     creditCache
	now        func() time.Time
}

// keepAlive is how often an idle event stream sends a comment, so proxies
// and mobile networks do not drop it.
const keepAlive = 20 * time.Second

func (h *Handler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// NewHandler wires routes and enforces the bearer token on every request.
// root bounds all runs: use a signal-derived context from the composition root
// so server shutdown stops active agents.
func NewHandler(runner *application.SessionRunner, token string, root ...context.Context) *Handler {
	ctx := context.Background()
	if len(root) > 0 && root[0] != nil {
		ctx = root[0]
	}
	h := &Handler{Runner: runner, Token: token, root: ctx}
	h.previewKey = make([]byte, 32)
	if _, err := rand.Read(h.previewKey); err != nil {
		h.previewKey = nil // previews disabled rather than predictable
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", h.info)
	mux.HandleFunc("GET /v1/runs", h.listRuns)
	mux.HandleFunc("POST /v1/runs", h.start)
	mux.HandleFunc("GET /v1/runs/{id}", h.status)
	mux.HandleFunc("GET /v1/runs/{id}/events", h.events)
	mux.HandleFunc("POST /v1/runs/{id}/approvals/{callID}", h.approve)
	mux.HandleFunc("POST /v1/runs/{id}/cancel", h.cancel)
	mux.HandleFunc("POST /v1/runs/{id}/auto-approve", h.autoApprove)
	mux.HandleFunc("GET /v1/runs/{id}/files", h.listFiles)
	mux.HandleFunc("GET /v1/runs/{id}/diff", h.getDiff)
	mux.HandleFunc("GET /v1/files", h.getFile)
	mux.HandleFunc("POST /v1/previews", h.createPreview)
	mux.HandleFunc("GET /v1/sessions", h.listSessions)
	mux.HandleFunc("GET /v1/sessions/{id}", h.getSession)
	mux.HandleFunc("GET /v1/history", h.listHistory)
	mux.HandleFunc("GET /v1/usage", h.getUsage)
	mux.HandleFunc("GET /v1/credit", h.getCredit)
	h.Mux = mux
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	ip := h.Guard.ClientIP(r)
	if ok, retry := h.Guard.Permit(ip); !ok {
		if retry > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			http.Error(w, "too many failed attempts; try again later", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	isAPI := r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/")
	switch {
	case strings.HasPrefix(r.URL.Path, "/preview/"):
		h.servePreview(w, r)
		return
	case !isAPI && h.Web != nil:
		h.serveWeb(w, r)
		return
	}
	if !h.authorized(r) {
		h.Guard.Fail(ip)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	h.Guard.Succeed(ip)
	w.Header().Set("Cache-Control", "no-store")
	h.Mux.ServeHTTP(w, r)
}

func (h *Handler) authorized(r *http.Request) bool {
	want := "Bearer " + h.Token
	got := r.Header.Get("Authorization")
	return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, domain.ErrRunNotFound), errors.Is(err, domain.ErrApprovalClosed),
		errors.Is(err, domain.ErrFileNotChanged):
		code = http.StatusNotFound
	case errors.Is(err, domain.ErrTooManyRuns):
		code = http.StatusTooManyRequests
	case errors.Is(err, domain.ErrInvalidRun), errors.Is(err, errBadRequest):
		code = http.StatusBadRequest
	default:
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

type startRequest struct {
	Prompt    string `json:"prompt"`
	SessionID string `json:"session_id,omitempty"`
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	var in startRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPromptChars+1024))
	if err := dec.Decode(&in); err != nil {
		fail(w, fmt.Errorf("%w: invalid body: %v", errBadRequest, err))
		return
	}
	if len(in.Prompt) > maxPromptChars {
		fail(w, fmt.Errorf("%w: prompt too long (max %d chars)", errBadRequest, maxPromptChars))
		return
	}
	// A run outlives this request: the handler returns immediately with 202,
	// which cancels r.Context(). Cancellation is explicit via /cancel or server
	// shutdown, so start from a detached context here.
	id, err := h.Runner.Start(h.root, domain.StartRequest{Prompt: in.Prompt, SessionID: strings.TrimSpace(in.SessionID)})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	run, err := h.Runner.Status(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toRunView(run))
}

type runView struct {
	ID               string     `json:"id"`
	Status           string     `json:"status"`
	Started          time.Time  `json:"started"`
	Finished         *time.Time `json:"finished"`
	Error            string     `json:"error,omitempty"`
	Prompt           string     `json:"prompt"`
	SessionID        string     `json:"session_id"`
	PendingApprovals int        `json:"pending_approvals"`
	FilesChanged     int        `json:"files_changed"`
	AutoApprove      bool       `json:"auto_approve"`
	PromptIn         int        `json:"prompt_tokens"`
	CompletionOut    int        `json:"completion_tokens"`
}

type fileEventView struct {
	Path    string `json:"path"`
	Created bool   `json:"created"`
	Kind    string `json:"kind"`
}

type eventView struct {
	Kind     domain.EventKind       `json:"kind"`
	Seq      int                    `json:"seq"`
	At       time.Time              `json:"at"`
	Deadline *time.Time             `json:"deadline,omitempty"`
	Allow    *bool                  `json:"allow,omitempty"`
	File     *fileEventView         `json:"file,omitempty"`
	Text     string                 `json:"text,omitempty"`
	Call     *conversation.ToolCall `json:"call,omitempty"`
	Output   string                 `json:"output,omitempty"`
	Err      string                 `json:"error,omitempty"`
	Usage    *llm.Usage             `json:"usage,omitempty"`
	Status   domain.Status          `json:"status,omitempty"`
	RunID    string                 `json:"run_id,omitempty"`
	Messages []conversation.Message `json:"messages,omitempty"`
}

// events streams the observer journal as SSE, replaying past events first.
// Each event carries its journal index as the SSE id; a client that
// reconnects with Last-Event-ID gets only what it missed.
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	after := -1
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < -1 {
			fail(w, fmt.Errorf("%w: invalid Last-Event-ID", errBadRequest))
			return
		}
		after = n
	}
	ch, cleanup, err := h.Runner.SubscribeAfter(r.Context(), r.PathValue("id"), after)
	if err != nil {
		fail(w, err)
		return
	}
	defer cleanup()
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	ping := time.NewTicker(keepAlive)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case e, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(toEventView(e))
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func toEventView(e domain.Event) eventView {
	v := eventView{
		Kind: e.Kind, Seq: e.Seq, At: e.At, Text: e.Text, Call: e.Call, Output: e.Output,
		Err: e.Err, Usage: e.Usage, Status: e.Status, RunID: e.RunID, Messages: e.Messages,
	}
	if !e.Deadline.IsZero() {
		d := e.Deadline
		v.Deadline = &d
	}
	if e.Kind == domain.EventApprovalClosed || e.Kind == domain.EventAutoApprove {
		a := e.Allow
		v.Allow = &a
	}
	if e.File != nil {
		v.File = &fileEventView{Path: e.File.Path, Created: e.File.Created, Kind: previewKind(e.File.Path)}
	}
	return v
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Allow  bool `json:"allow"`
		Always bool `json:"always"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in); err != nil {
		fail(w, fmt.Errorf("%w: invalid body: %v", errBadRequest, err))
		return
	}
	if in.Always && !in.Allow {
		fail(w, fmt.Errorf("%w: always needs allow", errBadRequest))
		return
	}
	if err := h.Runner.Approve(r.PathValue("id"), domain.Approval{
		CallID: r.PathValue("callID"), Allow: in.Allow, Always: in.Always,
	}); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// autoApprove turns "always allow" on or off for a run and its session.
func (h *Handler) autoApprove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in); err != nil || in.Enabled == nil {
		fail(w, fmt.Errorf("%w: body must be {\"enabled\": true|false}", errBadRequest))
		return
	}
	run, err := h.Runner.SetAutoApprove(r.PathValue("id"), *in.Enabled)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toRunView(run))
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) {
	if err := h.Runner.Cancel(r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ValidateBindAddr rejects wildcard binds, matching cmd/figma-mcp's rule.
func ValidateBindAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("-addr is required (e.g. 127.0.0.1:8080)")
	}
	if strings.HasPrefix(addr, ":") || strings.HasPrefix(addr, "0.0.0.0:") || strings.HasPrefix(addr, "[::]:") {
		return errors.New("-addr must bind to a specific address (e.g. 127.0.0.1:8080), not all interfaces")
	}
	return nil
}

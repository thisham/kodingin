// Package remote delivers the SessionRunner use case over HTTP + SSE.
// It is a transport adapter: it knows nothing about tool implementations,
// the LLM client or the session store.
package remote

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
)

const maxPromptChars = 100_000

// errBadRequest marks handler-level input errors so fail() can distinguish
// them from internal failures without knowing their text.
var errBadRequest = errors.New("bad request")

// Handler is an http.Handler for the v1 remote-run API.
type Handler struct {
	Runner *application.SessionRunner
	Token  string
	Mux    *http.ServeMux
	root   context.Context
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
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", h.start)
	mux.HandleFunc("GET /v1/runs/{id}", h.status)
	mux.HandleFunc("GET /v1/runs/{id}/events", h.events)
	mux.HandleFunc("POST /v1/runs/{id}/approvals/{callID}", h.approve)
	mux.HandleFunc("POST /v1/runs/{id}/cancel", h.cancel)
	h.Mux = mux
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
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
	case errors.Is(err, domain.ErrRunNotFound), errors.Is(err, domain.ErrApprovalClosed):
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
	writeJSON(w, http.StatusOK, runView{
		ID: run.ID, Status: string(run.Status), Started: run.Started,
		Error: run.Error, PromptIn: run.PromptIn, CompletionOut: run.CompletionOut,
	})
}

type runView struct {
	ID            string    `json:"id"`
	Status        string    `json:"status"`
	Started       time.Time `json:"started"`
	Error         string    `json:"error,omitempty"`
	PromptIn      int       `json:"prompt_tokens"`
	CompletionOut int       `json:"completion_tokens"`
}

type eventView struct {
	Kind     domain.EventKind       `json:"kind"`
	At       time.Time              `json:"at"`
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
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	ch, cleanup, err := h.Runner.Subscribe(r.Context(), r.PathValue("id"))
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
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(eventView{
				Kind: e.Kind, At: e.At, Text: e.Text, Call: e.Call, Output: e.Output,
				Err: e.Err, Usage: e.Usage, Status: e.Status, RunID: e.RunID, Messages: e.Messages,
			})
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Allow bool `json:"allow"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in); err != nil {
		fail(w, fmt.Errorf("%w: invalid body: %v", errBadRequest, err))
		return
	}
	if err := h.Runner.Approve(r.PathValue("id"), domain.Approval{
		CallID: r.PathValue("callID"), Allow: in.Allow,
	}); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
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

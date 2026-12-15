package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/credit"
	"github.com/thisham/kodingin/internal/domain/history"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/session"
	"github.com/thisham/kodingin/internal/domain/usage"
)

// Read-only ports the web client needs. Each is optional: a nil port makes its
// endpoint answer 404 "not configured", so tests and minimal setups can skip it.
type (
	SessionStore interface {
		List(ctx context.Context, limit int) ([]session.Session, error)
		Load(ctx context.Context, id string) (session.Session, error)
	}
	HistoryStore interface {
		Recent(ctx context.Context, n int) ([]history.Entry, error)
	}
	UsageStore interface {
		Since(ctx context.Context, t time.Time) ([]usage.Record, error)
	}
	// Files reads the shared -C workspace (sandboxed, symlink-safe).
	Files interface {
		Rel(path string) (string, error)
		ReadFile(rel string, max int64) (data []byte, exists, truncated bool, err error)
	}
)

// Info describes the server to the client; set by the composition root.
type Info struct {
	Version     string `json:"version"`
	Workdir     string `json:"workdir"`
	Model       string `json:"model"`
	AutoApprove bool   `json:"auto_approve"`
	MaxRuns     int    `json:"max_runs"`
}

const (
	defaultListLimit = 20
	maxListLimit     = 100
	maxTranscript    = 1 << 20
	maxDownload      = 10 << 20
)

var errNotConfigured = errors.New("not configured on this server")

func listLimit(r *http.Request) (int, error) {
	s := r.URL.Query().Get("limit")
	if s == "" {
		return defaultListLimit, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxListLimit {
		return 0, fmt.Errorf("%w: limit must be 1-%d", errBadRequest, maxListLimit)
	}
	return n, nil
}

func (h *Handler) info(w http.ResponseWriter, _ *http.Request) {
	in := h.Info
	in.MaxRuns = h.Runner.MaxRuns()
	writeJSON(w, http.StatusOK, in)
}

func toRunView(run domain.Run) runView {
	v := runView{
		ID: run.ID, Status: string(run.Status), Started: run.Started,
		Error: run.Error, PromptIn: run.PromptIn, CompletionOut: run.CompletionOut,
		Prompt: run.Prompt, SessionID: run.SessionID,
		PendingApprovals: run.PendingApprovals, FilesChanged: run.FilesChanged,
		AutoApprove: run.AutoApprove,
	}
	if !run.Finished.IsZero() {
		f := run.Finished
		v.Finished = &f
	}
	return v
}

func (h *Handler) listRuns(w http.ResponseWriter, r *http.Request) {
	limit, err := listLimit(r)
	if err != nil {
		fail(w, err)
		return
	}
	runs := h.Runner.List(0)
	active := 0
	for _, run := range runs {
		if run.Status == domain.StatusRunning {
			active++
		}
	}
	if len(runs) > limit {
		runs = runs[:limit]
	}
	views := make([]runView, 0, len(runs))
	for _, run := range runs {
		views = append(views, toRunView(run))
	}
	writeJSON(w, http.StatusOK, map[string]any{"max_active": h.Runner.MaxRuns(), "active": active, "runs": views})
}

type sessionView struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Workdir     string    `json:"workdir"`
	Model       string    `json:"model"`
	Created     time.Time `json:"created"`
	Updated     time.Time `json:"updated"`
	Turns       int       `json:"turns"`
	SameWorkdir bool      `json:"same_workdir"`
}

func (h *Handler) toSessionView(s session.Session) sessionView {
	return sessionView{
		ID: s.ID, Title: s.Title, Workdir: s.Workdir, Model: s.Model,
		Created: s.Created, Updated: s.Updated, Turns: s.Turns(),
		SameWorkdir: s.Workdir == h.Info.Workdir,
	}
}

func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	if h.Sessions == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sessions " + errNotConfigured.Error()})
		return
	}
	limit, err := listLimit(r)
	if err != nil {
		fail(w, err)
		return
	}
	list, err := h.Sessions.List(r.Context(), limit)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]sessionView, 0, len(list))
	for _, s := range list {
		out = append(out, h.toSessionView(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

type messageView struct {
	Role       string                  `json:"role"`
	Content    string                  `json:"content,omitempty"`
	ToolCalls  []conversation.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string                  `json:"tool_call_id,omitempty"`
}

func (h *Handler) getSession(w http.ResponseWriter, r *http.Request) {
	if h.Sessions == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sessions " + errNotConfigured.Error()})
		return
	}
	id := r.PathValue("id")
	if !validID(id) {
		fail(w, fmt.Errorf("%w: invalid session id", errBadRequest))
		return
	}
	s, err := h.Sessions.Load(r.Context(), id)
	if errors.Is(err, session.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	// Newest messages are kept when the transcript exceeds the cap.
	var msgs []messageView
	size, truncated := 0, false
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := s.Messages[i]
		if m.Role == conversation.RoleSystem {
			continue
		}
		v := messageView{Role: string(m.Role), Content: capText(m.Content, 20_000), ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID}
		size += len(v.Content) + 256
		for _, c := range m.ToolCalls {
			size += len(c.Arguments)
		}
		if size > maxTranscript {
			truncated = true
			break
		}
		msgs = append(msgs, v)
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session": h.toSessionView(s), "messages": msgs, "truncated": truncated,
	})
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && cut < len(s) && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "\n…[truncated]"
}

// validID mirrors the session store's id rule before any IO.
func validID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-') {
			return false
		}
	}
	return true
}

func (h *Handler) listHistory(w http.ResponseWriter, r *http.Request) {
	if h.History == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "history " + errNotConfigured.Error()})
		return
	}
	limit, err := listLimit(r)
	if err != nil {
		fail(w, err)
		return
	}
	entries, err := h.History.Recent(r.Context(), limit)
	if err != nil {
		fail(w, err)
		return
	}
	type entryView struct {
		Time    time.Time `json:"time"`
		Workdir string    `json:"workdir"`
		Prompt  string    `json:"prompt"`
	}
	out := make([]entryView, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- { // the store returns oldest first
		e := entries[i]
		out = append(out, entryView{e.Time, e.Workdir, capText(e.Prompt, 20_000)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out})
}

type totalsView struct {
	Calls      int `json:"calls"`
	Prompt     int `json:"prompt_tokens"`
	Cached     int `json:"cached_tokens"`
	Completion int `json:"completion_tokens"`
}

func viewTotals(t usage.Totals) totalsView {
	return totalsView{t.Calls, t.Prompt, t.Cached, t.Completion}
}

func (h *Handler) getUsage(w http.ResponseWriter, r *http.Request) {
	if h.Usage == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "usage " + errNotConfigured.Error()})
		return
	}
	now := h.clock().In(time.Local)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	recs, err := h.Usage.Since(r.Context(), today.AddDate(0, 0, -29))
	if err != nil {
		fail(w, err)
		return
	}
	type periodView struct {
		Period string `json:"period"`
		totalsView
	}
	type modelView struct {
		Model string `json:"model"`
		totalsView
	}
	type dayView struct {
		Date   string `json:"date"`
		Tokens int    `json:"tokens"`
	}
	periods := []periodView{}
	for _, p := range []struct {
		name string
		from time.Time
	}{{"today", today}, {"7d", today.AddDate(0, 0, -6)}, {"30d", today.AddDate(0, 0, -29)}} {
		periods = append(periods, periodView{p.name, viewTotals(usage.Summarize(usage.Since(recs, p.from)).Total)})
	}
	daily := make([]dayView, 7)
	for i := range daily {
		d := today.AddDate(0, 0, i-6)
		daily[i].Date = d.Format("2006-01-02")
	}
	for _, rec := range recs {
		t := rec.Time.In(now.Location())
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, now.Location())
		if i := int(day.Sub(today.AddDate(0, 0, -6)).Hours()/24 + 0.5); i >= 0 && i < 7 {
			daily[i].Tokens += rec.Prompt + rec.Completion
		}
	}
	byModel := []modelView{}
	for _, m := range usage.Summarize(recs).ByModel {
		byModel = append(byModel, modelView{m.Model, viewTotals(m.Totals)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"periods": periods, "daily": daily, "by_model_30d": byModel})
}

// creditCache keeps one Helipod report for a minute: each read is a remote call.
type creditCache struct {
	mu     sync.Mutex
	at     time.Time
	report credit.Report
}

func (h *Handler) getCredit(w http.ResponseWriter, r *http.Request) {
	if h.Credit == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "credit unavailable: run /usage-credit login on the server"})
		return
	}
	h.credit.mu.Lock()
	defer h.credit.mu.Unlock()
	if h.credit.at.IsZero() || h.clock().Sub(h.credit.at) > time.Minute {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		rep, err := h.Credit.Credit(ctx)
		if errors.Is(err, credit.ErrNoKey) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "credit unavailable: run /usage-credit login on the server"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Helipod: " + err.Error()})
			return
		}
		h.credit.report, h.credit.at = rep, h.clock()
	}
	rep := h.credit.report
	type balance struct {
		Balance, Held, FreeCredit, Available, Wallet float64
	}
	out := map[string]any{
		"currency": rep.Currency, "balance_note": rep.BalanceNote,
		"month_charge": rep.MonthCharge, "month_saved": rep.MonthSaved,
		"month_models": rep.MonthModels, "period": rep.Period,
	}
	if rep.Balance != nil {
		b := *rep.Balance
		out["balance"] = map[string]float64{
			"balance": b.Balance, "held": b.Held, "free_credit": b.FreeCredit,
			"available": b.Available, "wallet": b.Wallet,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- artifacts: changed files, diffs, downloads

type fileView struct {
	Path    string    `json:"path"`
	Created bool      `json:"created"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
}

// previewKind classifies a file for the client: html, markdown, svg, image or text.
func previewKind(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".htm":
		return "html"
	case ".md", ".markdown":
		return "markdown"
	case ".svg":
		return "svg"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".ico":
		return "image"
	default:
		return "text"
	}
}

func (h *Handler) listFiles(w http.ResponseWriter, r *http.Request) {
	changes, err := h.Runner.Changes(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]fileView, 0, len(changes))
	for _, c := range changes {
		out = append(out, fileView{c.Path, c.Created, c.At, previewKind(c.Path)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out})
}

func (h *Handler) getDiff(w http.ResponseWriter, r *http.Request) {
	d, err := h.Runner.Diff(r.PathValue("id"), r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": d.Path, "before": d.Before, "after": d.After,
		"existed_before": d.ExistedBefore, "exists": d.Exists,
		"truncated": d.Truncated, "binary": d.Binary, "kind": previewKind(d.Path),
	})
}

// getFile returns one workspace file's bytes for download or client-side
// rendering. It is always an attachment and sandboxed if opened directly.
func (h *Handler) getFile(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "files " + errNotConfigured.Error()})
		return
	}
	rel, err := h.Files.Rel(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	data, exists, truncated, err := h.Files.ReadFile(rel, maxDownload)
	if err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	if !exists {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
		return
	}
	if truncated {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": fmt.Sprintf("file is over %d MiB", maxDownload>>20)})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(path.Base(rel)))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (h *Handler) createPreview(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil || len(h.previewKey) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "previews " + errNotConfigured.Error()})
		return
	}
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		fail(w, fmt.Errorf("%w: invalid body: %v", errBadRequest, err))
		return
	}
	rel, err := h.Files.Rel(in.Path)
	if err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	if previewKind(rel) != "html" {
		fail(w, fmt.Errorf("%w: only .html files get a live preview", errBadRequest))
		return
	}
	exp := h.clock().Add(previewTTL)
	ticket := h.signTicket(path.Dir(rel), exp)
	writeJSON(w, http.StatusOK, map[string]any{
		"url":     "/preview/" + ticket + "/" + escapePath(rel),
		"expires": exp.UTC(),
	})
}

func escapePath(rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = pathEscape(p)
	}
	return strings.Join(parts, "/")
}

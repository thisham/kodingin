package remote

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Live HTML previews.
//
// An HTML artifact is loaded in an <iframe sandbox="allow-scripts"> from
// /preview/<ticket>/<path>. An iframe cannot send the bearer token, so the
// URL carries a ticket instead: an HMAC over one directory and an expiry,
// signed with a key that lives only in this process. A ticket grants read
// access to files under that directory for previewTTL and nothing else; it
// cannot call /v1. Every preview response carries a CSP `sandbox` directive,
// so even opened directly in a tab it runs in an opaque origin that cannot
// read the UI's storage (where the token is) or make network requests.

const previewTTL = 10 * time.Minute

// previewCSP lets an artifact run its own inline and same-directory scripts
// and styles, and nothing else: no fetch/XHR/WebSocket, no form posts.
const previewCSP = "sandbox allow-scripts allow-forms allow-modals allow-popups; " +
	"default-src 'none'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; " +
	"style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; " +
	"media-src 'self' data: blob:; connect-src 'none'; form-action 'none'; " +
	"base-uri 'none'; frame-ancestors 'self'"

var b64 = base64.RawURLEncoding

func pathEscape(s string) string { return url.PathEscape(s) }

func (h *Handler) signTicket(dir string, exp time.Time) string {
	payload := b64.EncodeToString([]byte(dir + "\n" + strconv.FormatInt(exp.Unix(), 10)))
	return payload + "." + b64.EncodeToString(h.mac(payload))
}

func (h *Handler) mac(payload string) []byte {
	m := hmac.New(sha256.New, h.previewKey)
	m.Write([]byte("kodingin-preview-v1\n" + payload))
	return m.Sum(nil)
}

// verifyTicket returns the directory a valid, unexpired ticket grants.
func (h *Handler) verifyTicket(ticket string) (string, bool) {
	if len(h.previewKey) == 0 {
		return "", false
	}
	payload, sig, ok := strings.Cut(ticket, ".")
	if !ok {
		return "", false
	}
	got, err := b64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, h.mac(payload)) {
		return "", false
	}
	raw, err := b64.DecodeString(payload)
	if err != nil {
		return "", false
	}
	dir, expS, ok := strings.Cut(string(raw), "\n")
	if !ok {
		return "", false
	}
	exp, err := strconv.ParseInt(expS, 10, 64)
	if err != nil || h.clock().Unix() > exp {
		return "", false
	}
	return dir, true
}

// servePreview handles GET /preview/<ticket>/<path>. Its own auth is the ticket.
func (h *Handler) servePreview(w http.ResponseWriter, r *http.Request) {
	ip := h.Guard.ClientIP(r)
	rest := strings.TrimPrefix(r.URL.Path, "/preview/")
	ticket, file, ok := strings.Cut(rest, "/")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	dir, valid := h.verifyTicket(ticket)
	if !ok || !valid || h.Files == nil {
		h.Guard.Fail(ip)
		http.Error(w, "preview link expired or invalid: open it again from the app", http.StatusForbidden)
		return
	}
	rel, err := h.Files.Rel(file)
	if err != nil || !within(dir, rel) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	data, exists, truncated, err := h.Files.ReadFile(rel, maxDownload)
	if err != nil || !exists || truncated {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	hd := w.Header()
	hd.Set("Content-Security-Policy", previewCSP)
	hd.Set("X-Frame-Options", "SAMEORIGIN")
	hd.Set("Cache-Control", "no-store")
	hd.Set("Content-Type", previewType(rel))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

// within reports whether rel is dir itself or below it ("." is the root).
func within(dir, rel string) bool {
	if dir == "." || dir == "" {
		return true
	}
	return rel == dir || strings.HasPrefix(rel, dir+"/")
}

// previewType picks a Content-Type from the extension, falling back to plain
// text so an unknown file is never sniffed into something executable.
func previewType(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json"
	}
	if t := mime.TypeByExtension(ext); t != "" && !strings.HasPrefix(t, "text/html") {
		return t
	}
	return "text/plain; charset=utf-8"
}

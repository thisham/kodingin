package remote

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"strings"
)

func init() {
	// Not in every system MIME table; with nosniff a wrong type breaks the PWA manifest.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	_ = mime.AddExtensionType(".js", "text/javascript; charset=utf-8")
}

//go:embed all:web
var webFiles embed.FS

// WebUI is the embedded browser client (static files, no build step).
func WebUI() fs.FS {
	sub, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err) // the embed directive guarantees the directory
	}
	return sub
}

// uiCSP allows only this origin's own scripts, styles and API, blob: images
// for downloaded artifacts, and same-origin frames for sandboxed previews.
const uiCSP = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; " +
	"frame-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; " +
	"frame-ancestors 'none'"

// serveWeb serves the static client. It needs no token: it holds no data, and
// every /v1 call it makes carries the token the user enters.
func (h *Handler) serveWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Security-Policy", uiCSP)
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if st, err := fs.Stat(h.Web, name); err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	// Small app, deployed with the binary: revalidate every time.
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFileFS(w, r, h.Web, name)
}

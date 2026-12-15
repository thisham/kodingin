package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/history"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/session"
	"github.com/thisham/kodingin/internal/domain/tool"
	"github.com/thisham/kodingin/internal/domain/usage"
	"github.com/thisham/kodingin/internal/infrastructure/tools"
)

type fakeSessions struct{ list []session.Session }

func (f fakeSessions) List(context.Context, int) ([]session.Session, error) { return f.list, nil }
func (f fakeSessions) Load(_ context.Context, id string) (session.Session, error) {
	for _, s := range f.list {
		if s.ID == id {
			return s, nil
		}
	}
	return session.Session{}, session.ErrNotFound
}

type fakeHistory []history.Entry

func (f fakeHistory) Recent(context.Context, int) ([]history.Entry, error) { return f, nil }

type fakeUsage []usage.Record

func (f fakeUsage) Since(context.Context, time.Time) ([]usage.Record, error) { return f, nil }

// writeFileFactory builds agents whose single step writes page.html with the
// real sandboxed tool, so file tracking runs over a real directory.
type writeFileFactory struct {
	root string
}

func (f writeFileFactory) Build(domain.StartRequest) (*application.Agent, error) {
	client := &httpClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n == 1 {
			call := conversation.ToolCall{ID: "w1", Name: "write_file", Arguments: `{"path":"site/page.html","content":"<h1>new</h1>"}`}
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	sb := tools.Sandbox{Root: f.root}
	return application.NewAgent(client, tool.NewRegistry(tools.WriteFile{Sandbox: sb}), conversation.New("sys"), 5), nil
}

func fullServer(t *testing.T) (*httptest.Server, *Handler, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "site", "page.html"), []byte("<h1>old</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "site", "style.css"), []byte("h1{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "top.txt"), []byte("top"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := tools.Workspace{Sandbox: tools.Sandbox{Root: root}}
	r := application.NewSessionRunner(writeFileFactory{root}, nil, "test", root, true)
	r.SetWorkspace(ws)
	h := NewHandler(r, testToken)
	h.Info = Info{Version: "9.9.9", Workdir: root, Model: "test"}
	h.Files = ws
	h.Sessions = fakeSessions{list: []session.Session{{
		ID: "20261215-100000-abcdef", Title: "Hello", Workdir: root, Model: "test",
		Messages: []conversation.Message{{Role: conversation.RoleSystem, Content: "sys"}, {Role: conversation.RoleUser, Content: "hi"}, {Role: conversation.RoleAssistant, Content: "hello"}},
	}}}
	h.History = fakeHistory{{Prompt: "old"}, {Prompt: "new"}}
	h.Usage = fakeUsage{{Time: time.Now(), Model: "m", Prompt: 10, Completion: 5}}
	h.Web = fstest.MapFS{"index.html": {Data: []byte("<!doctype html><p>ui")}, "app.js": {Data: []byte("1")}}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, h, root
}

func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, body := request(t, http.MethodGet, url, "", true)
	if out != nil {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			t.Fatalf("GET %s: %v in %q", url, err, body)
		}
	}
	return resp.StatusCode
}

func TestWebUIServedWithoutTokenAndAPINeedsIt(t *testing.T) {
	srv, _, _ := fullServer(t)
	resp, body := request(t, http.MethodGet, srv.URL+"/", "", false)
	if resp.StatusCode != 200 || !strings.Contains(body, "ui") {
		t.Fatalf("index: %d %q", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("ui CSP = %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff")
	}
	if resp, _ := request(t, http.MethodGet, srv.URL+"/missing.js", "", false); resp.StatusCode != 404 {
		t.Fatalf("missing asset: %d", resp.StatusCode)
	}
	for _, p := range []string{"/v1/info", "/v1/runs", "/v1/sessions", "/v1/files?path=top.txt"} {
		if resp, _ := request(t, http.MethodGet, srv.URL+p, "", false); resp.StatusCode != 401 {
			t.Errorf("%s without token: %d", p, resp.StatusCode)
		}
	}
	var info Info
	if code := getJSON(t, srv.URL+"/v1/info", &info); code != 200 || info.Version != "9.9.9" || info.MaxRuns != application.MaxRemoteRuns {
		t.Fatalf("info %d %+v", code, info)
	}
}

func TestReadEndpoints(t *testing.T) {
	srv, _, _ := fullServer(t)
	var sess struct {
		Sessions []sessionView `json:"sessions"`
	}
	getJSON(t, srv.URL+"/v1/sessions", &sess)
	if len(sess.Sessions) != 1 || sess.Sessions[0].Turns != 1 || !sess.Sessions[0].SameWorkdir {
		t.Fatalf("sessions = %+v", sess)
	}
	var one struct {
		Messages []messageView `json:"messages"`
	}
	getJSON(t, srv.URL+"/v1/sessions/20261215-100000-abcdef", &one)
	if len(one.Messages) != 2 || one.Messages[0].Role != "user" {
		t.Fatalf("transcript = %+v (system prompt must be left out)", one.Messages)
	}
	if code := getJSON(t, srv.URL+"/v1/sessions/nope", nil); code != 404 {
		t.Fatalf("unknown session: %d", code)
	}
	if code := getJSON(t, srv.URL+"/v1/sessions/..%2Fetc", nil); code != 400 && code != 404 {
		t.Fatalf("bad session id: %d", code)
	}
	var hist struct {
		Entries []struct{ Prompt string } `json:"entries"`
	}
	getJSON(t, srv.URL+"/v1/history?limit=5", &hist)
	if len(hist.Entries) != 2 || hist.Entries[0].Prompt != "new" {
		t.Fatalf("history newest first: %+v", hist)
	}
	if code := getJSON(t, srv.URL+"/v1/history?limit=0", nil); code != 400 {
		t.Fatalf("bad limit: %d", code)
	}
	var use struct {
		Periods []struct {
			Period string `json:"period"`
			Prompt int    `json:"prompt_tokens"`
		} `json:"periods"`
		Daily []struct{ Tokens int } `json:"daily"`
	}
	getJSON(t, srv.URL+"/v1/usage", &use)
	if len(use.Periods) != 3 || use.Periods[0].Prompt != 10 || len(use.Daily) != 7 || use.Daily[6].Tokens != 15 {
		t.Fatalf("usage = %+v", use)
	}
	if code := getJSON(t, srv.URL+"/v1/credit", nil); code != 404 {
		t.Fatalf("credit without reader: %d", code)
	}
}

func TestArtifactsFlow(t *testing.T) {
	srv, h, _ := fullServer(t)
	_, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"write"}`, true)
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(body), &out)
	run := waitRun(t, srv.URL, out.ID, "completed")
	if run["files_changed"].(float64) != 1 {
		t.Fatalf("run = %v", run)
	}
	var list struct {
		Files []fileView `json:"files"`
	}
	getJSON(t, srv.URL+"/v1/runs/"+out.ID+"/files", &list)
	if len(list.Files) != 1 || list.Files[0].Path != "site/page.html" || list.Files[0].Kind != "html" || list.Files[0].Created {
		t.Fatalf("files = %+v", list)
	}
	var diff map[string]any
	getJSON(t, srv.URL+"/v1/runs/"+out.ID+"/diff?path=site/page.html", &diff)
	if diff["before"] != "<h1>old</h1>" || diff["after"] != "<h1>new</h1>" {
		t.Fatalf("diff = %v", diff)
	}
	if code := getJSON(t, srv.URL+"/v1/runs/"+out.ID+"/diff?path=top.txt", nil); code != 404 {
		t.Fatalf("unchanged diff: %d", code)
	}

	resp, raw := request(t, http.MethodGet, srv.URL+"/v1/files?path=site/page.html", "", true)
	if resp.StatusCode != 200 || raw != "<h1>new</h1>" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d %q %v", resp.StatusCode, raw, resp.Header)
	}
	if resp, _ := request(t, http.MethodGet, srv.URL+"/v1/files?path=../x", "", true); resp.StatusCode != 400 {
		t.Fatalf("escape download: %d", resp.StatusCode)
	}

	// Preview: a ticket for site/ serves site/* only, sandboxed.
	if resp, _ := request(t, http.MethodPost, srv.URL+"/v1/previews", `{"path":"top.txt"}`, true); resp.StatusCode != 400 {
		t.Fatalf("non-html preview: %d", resp.StatusCode)
	}
	_, body = request(t, http.MethodPost, srv.URL+"/v1/previews", `{"path":"site/page.html"}`, true)
	var pv struct{ URL string }
	_ = json.Unmarshal([]byte(body), &pv)
	if !strings.HasPrefix(pv.URL, "/preview/") {
		t.Fatalf("preview = %q", body)
	}
	resp, page := request(t, http.MethodGet, srv.URL+pv.URL, "", false)
	if resp.StatusCode != 200 || page != "<h1>new</h1>" {
		t.Fatalf("preview page: %d %q", resp.StatusCode, page)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox allow-scripts") || !strings.Contains(csp, "connect-src 'none'") {
		t.Fatalf("preview CSP = %q", csp)
	}
	sibling := strings.TrimSuffix(pv.URL, "page.html") + "style.css"
	if resp, _ := request(t, http.MethodGet, srv.URL+sibling, "", false); resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("sibling asset: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	ticket := strings.Split(strings.TrimPrefix(pv.URL, "/preview/"), "/")[0]
	if resp, _ := request(t, http.MethodGet, srv.URL+"/preview/"+ticket+"/top.txt", "", false); resp.StatusCode != 404 {
		t.Fatalf("outside ticket dir: %d", resp.StatusCode)
	}
	if resp, _ := request(t, http.MethodGet, srv.URL+"/preview/"+ticket+"x/site/page.html", "", false); resp.StatusCode != 403 {
		t.Fatalf("forged ticket: %d", resp.StatusCode)
	}
	h.now = func() time.Time { return time.Now().Add(previewTTL + time.Minute) }
	if resp, _ := request(t, http.MethodGet, srv.URL+pv.URL, "", false); resp.StatusCode != 403 {
		t.Fatalf("expired ticket: %d", resp.StatusCode)
	}
}

func TestSSEIdsAndLastEventID(t *testing.T) {
	srv, _, _ := fullServer(t)
	_, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"write"}`, true)
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(body), &out)
	waitRun(t, srv.URL, out.ID, "completed")

	read := func(lastID string) (ids []string, kinds []string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/runs/"+out.ID+"/events", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		if lastID != "" {
			req.Header.Set("Last-Event-ID", lastID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "id: "); ok {
				ids = append(ids, v)
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				var e eventView
				_ = json.Unmarshal([]byte(v), &e)
				kinds = append(kinds, string(e.Kind))
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, kinds
	}
	ids, kinds := read("")
	if len(ids) < 4 || ids[0] != "0" || kinds[len(kinds)-1] != "status" {
		t.Fatalf("ids %v kinds %v", ids, kinds)
	}
	found := false
	for _, k := range kinds {
		found = found || k == "file_changed"
	}
	if !found {
		t.Fatalf("no file_changed in %v", kinds)
	}
	tail, _ := read(ids[len(ids)-2])
	if len(tail) != 1 || tail[0] != ids[len(ids)-1] {
		t.Fatalf("resume tail = %v", tail)
	}
}

func TestGuardLockoutAndAllowList(t *testing.T) {
	r := application.NewSessionRunner(&httpFactory{client: &httpClient{}}, nil, "test", "/work", false)
	h := NewHandler(r, testToken)
	g := NewGuard(nil, false)
	g.MaxFailures = 3
	h.Guard = g
	srv := httptest.NewServer(h)
	defer srv.Close()
	for i := 0; i < 3; i++ {
		if resp, _ := request(t, http.MethodGet, srv.URL+"/v1/runs", "", false); resp.StatusCode != 401 {
			t.Fatalf("attempt %d: %d", i, resp.StatusCode)
		}
	}
	resp, _ := request(t, http.MethodGet, srv.URL+"/v1/runs", "", true)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("locked out with a good token: %d", resp.StatusCode)
	}

	allow, err := ParseAllowList("10.0.0.0/8, 192.168.1.7")
	if err != nil || len(allow) != 2 {
		t.Fatalf("allow list: %v %v", allow, err)
	}
	h.Guard = NewGuard(allow, false)
	if resp, _ := request(t, http.MethodGet, srv.URL+"/v1/runs", "", true); resp.StatusCode != 403 {
		t.Fatalf("loopback not in allowlist: %d", resp.StatusCode)
	}
	if _, err := ParseAllowList("nonsense"); err == nil {
		t.Fatal("bad allowlist accepted")
	}
}

func TestGuardClientIP(t *testing.T) {
	g := NewGuard(nil, true)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9")
	if got := g.ClientIP(r); got != netip.MustParseAddr("203.0.113.9") {
		t.Fatalf("behind proxy: %v", got)
	}
	r.RemoteAddr = "198.51.100.1:5000" // not the local proxy: header ignored
	if got := g.ClientIP(r); got != netip.MustParseAddr("198.51.100.1") {
		t.Fatalf("direct peer: %v", got)
	}
	g.TrustProxy = false
	r.RemoteAddr = "127.0.0.1:5000"
	if got := g.ClientIP(r); got != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("untrusted proxy: %v", got)
	}
}

package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	domain "github.com/thisham/kodingin/internal/domain/remote"
	"github.com/thisham/kodingin/internal/domain/tool"
)

type httpClient struct {
	mu       sync.Mutex
	calls    int
	complete func(ctx context.Context, n int) (conversation.Message, llm.Usage, error)
}

func (c *httpClient) Complete(ctx context.Context, _ []conversation.Message, _ []tool.Tool) (conversation.Message, llm.Usage, error) {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()
	if c.complete != nil {
		return c.complete(ctx, n)
	}
	return conversation.Message{Role: "assistant", Content: "answer"}, llm.Usage{PromptTokens: 3, CompletionTokens: 1}, nil
}

type httpFactory struct{ client *httpClient }

func (f *httpFactory) Build(domain.StartRequest) (*application.Agent, error) {
	return application.NewAgent(f.client, tool.NewRegistry(), conversation.New("sys"), 5), nil
}

const testToken = "secret-token"

func testServer(client *httpClient) *httptest.Server {
	r := application.NewSessionRunner(&httpFactory{client: client}, nil, "test", "/work", false)
	return httptest.NewServer(NewHandler(r, testToken))
}

func request(t *testing.T, method, url, body string, auth bool) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(buf)
}

func waitRun(t *testing.T, base, id, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, body := request(t, http.MethodGet, base+"/v1/runs/"+id, "", true)
		var m map[string]any
		_ = json.Unmarshal([]byte(body), &m)
		if m["status"] == want {
			return m
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s did not reach %s", id, want)
	return nil
}

func TestAuth(t *testing.T) {
	srv := testServer(&httpClient{})
	defer srv.Close()
	cases := []struct {
		name, auth string
		want       int
	}{
		{"missing", "", http.StatusUnauthorized},
		{"wrong", "Bearer wrong", http.StatusUnauthorized},
		{"malformed", testToken, http.StatusUnauthorized},
		{"valid", "Bearer " + testToken, http.StatusAccepted},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/runs", strings.NewReader(`{"prompt":"go"}`))
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("got %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}

func TestStartAndStatus(t *testing.T) {
	srv := testServer(&httpClient{})
	defer srv.Close()
	resp, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"inspect"}`, true)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var out struct{ ID string }
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.ID == "" {
		t.Fatalf("bad response %s: %v", body, err)
	}
	run := waitRun(t, srv.URL, out.ID, "completed")
	if run["prompt_tokens"] != float64(3) || run["completion_tokens"] != float64(1) {
		t.Fatalf("usage not reported: %v", run)
	}
	if _, body := request(t, http.MethodGet, srv.URL+"/v1/runs/missing", "", true); !strings.Contains(body, "run not found") {
		t.Fatalf("missing run: %s", body)
	}
}

func TestStartValidation(t *testing.T) {
	srv := testServer(&httpClient{})
	defer srv.Close()
	cases := []struct {
		name, body string
		want       int
	}{
		{"blank", `{"prompt":"  "}`, http.StatusBadRequest},
		{"invalid json", `{`, http.StatusBadRequest},
		{"bad session id", `{"prompt":"go","session_id":"../x"}`, http.StatusBadRequest},
		{"too long", `{"prompt":"` + strings.Repeat("x", maxPromptChars+1) + `"}`, http.StatusBadRequest},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := request(t, http.MethodPost, srv.URL+"/v1/runs", tt.body, true)
			if resp.StatusCode != tt.want {
				t.Fatalf("got %d (%s), want %d", resp.StatusCode, body, tt.want)
			}
		})
	}
}

func TestSSEEvents(t *testing.T) {
	srv := testServer(&httpClient{})
	defer srv.Close()
	_, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"go"}`, true)
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(body), &out)
	waitRun(t, srv.URL, out.ID, "completed")

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/runs/"+out.ID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req = req.WithContext(ctx)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content type %q", got)
	}
	sc := bufio.NewScanner(resp.Body)
	kinds := map[string]bool{}
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e); err != nil {
			t.Fatal(err)
		}
		kinds[e["kind"].(string)] = true
		if e["kind"] == "assistant_text" && e["text"] != "answer" {
			t.Fatalf("unexpected text %v", e["text"])
		}
		if e["kind"] == "status" {
			return
		}
	}
	if !kinds["assistant_text"] || !kinds["usage"] {
		t.Fatalf("missing events: %v", kinds)
	}
}

func TestCancelEndpoint(t *testing.T) {
	entered := make(chan struct{})
	client := &httpClient{complete: func(ctx context.Context, _ int) (conversation.Message, llm.Usage, error) {
		close(entered)
		<-ctx.Done()
		return conversation.Message{}, llm.Usage{}, ctx.Err()
	}}
	srv := testServer(client)
	defer srv.Close()
	_, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"go"}`, true)
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(body), &out)
	<-entered
	resp, cancelBody := request(t, http.MethodPost, srv.URL+"/v1/runs/"+out.ID+"/cancel", "", true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel: %d %s", resp.StatusCode, cancelBody)
	}
	waitRun(t, srv.URL, out.ID, "cancelled")
}

func TestApprovalEndpoint(t *testing.T) {
	call := conversation.ToolCall{ID: "call-1", Name: "write_file", Arguments: `{}`}
	client := &httpClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n == 1 {
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	// The runner's factory must expose a dangerous tool for the gate to fire.
	r := application.NewSessionRunner(&approvalFactory{client: client}, nil, "test", "/work", false)
	srv := httptest.NewServer(NewHandler(r, testToken))
	defer srv.Close()
	_, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"write"}`, true)
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(body), &out)

	// Wait for the approval request to appear via the SSE stream.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/runs/"+out.ID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"kind":"approval_request"`) {
			break
		}
	}
	respApproval, answer := request(t, http.MethodPost,
		srv.URL+"/v1/runs/"+out.ID+"/approvals/call-1", `{"allow":true}`, true)
	if respApproval.StatusCode != http.StatusOK {
		t.Fatalf("approve: %d %s", respApproval.StatusCode, answer)
	}
	waitRun(t, srv.URL, out.ID, "completed")
	if _, body := request(t, http.MethodPost, srv.URL+"/v1/runs/"+out.ID+"/approvals/call-1", `{"allow":true}`, true); !strings.Contains(body, "closed") {
		t.Fatalf("closed approval should 404: %s", body)
	}
}

func TestValidateBindAddr(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8080", true},
		{"localhost:9000", true},
		{"", false},
		{":8080", false},
		{"0.0.0.0:8080", false},
		{"[::]:8080", false},
	}
	for _, tt := range cases {
		t.Run(tt.addr, func(t *testing.T) {
			err := ValidateBindAddr(tt.addr)
			if (err == nil) != tt.want {
				t.Fatalf("ValidateBindAddr(%q) = %v, want ok=%v", tt.addr, err, tt.want)
			}
		})
	}
}

type approvalFactory struct{ client *httpClient }

func (f *approvalFactory) Build(domain.StartRequest) (*application.Agent, error) {
	return application.NewAgent(f.client, tool.NewRegistry(gateTool{}), conversation.New("sys"), 5), nil
}

type gateTool struct{}

func (gateTool) Name() string            { return "write_file" }
func (gateTool) Description() string     { return "test" }
func (gateTool) Dangerous() bool         { return true }
func (gateTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (gateTool) Run(context.Context, json.RawMessage) (string, error) {
	return "ok", nil
}

func TestAlwaysAllowEndpoints(t *testing.T) {
	call := conversation.ToolCall{ID: "call-1", Name: "write_file", Arguments: `{}`}
	client := &httpClient{complete: func(_ context.Context, n int) (conversation.Message, llm.Usage, error) {
		if n == 1 {
			return conversation.Message{Role: "assistant", ToolCalls: []conversation.ToolCall{call}}, llm.Usage{}, nil
		}
		return conversation.Message{Role: "assistant", Content: "done"}, llm.Usage{}, nil
	}}
	r := application.NewSessionRunner(&approvalFactory{client: client}, nil, "test", "/work", false)
	srv := httptest.NewServer(NewHandler(r, testToken))
	defer srv.Close()

	if resp, _ := request(t, http.MethodPost, srv.URL+"/v1/runs/nope/auto-approve", `{"enabled":true}`, true); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown run: %d", resp.StatusCode)
	}
	if resp, _ := request(t, http.MethodPost, srv.URL+"/v1/runs/nope/approvals/x", `{"allow":false,"always":true}`, true); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("always without allow: %d", resp.StatusCode)
	}

	_, body := request(t, http.MethodPost, srv.URL+"/v1/runs", `{"prompt":"write"}`, true)
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(body), &out)
	if resp, _ := request(t, http.MethodPost, srv.URL+"/v1/runs/"+out.ID+"/auto-approve", `{}`, true); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing enabled: %d", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/runs/"+out.ID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"kind":"approval_request"`) {
			break
		}
	}
	if resp, body := request(t, http.MethodPost, srv.URL+"/v1/runs/"+out.ID+"/approvals/call-1", `{"allow":true,"always":true}`, true); resp.StatusCode != http.StatusOK {
		t.Fatalf("always: %d %s", resp.StatusCode, body)
	}
	sawEvent := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"kind":"auto_approve"`) && strings.Contains(sc.Text(), `"allow":true`) {
			sawEvent = true
			break
		}
	}
	if !sawEvent {
		t.Fatal("no auto_approve event on the stream")
	}
	run := waitRun(t, srv.URL, out.ID, "completed")
	if run["auto_approve"] != true {
		t.Fatalf("run view: %v", run)
	}
	resp2, body := request(t, http.MethodPost, srv.URL+"/v1/runs/"+out.ID+"/auto-approve", `{"enabled":false}`, true)
	if resp2.StatusCode != http.StatusOK || !strings.Contains(body, `"auto_approve":false`) {
		t.Fatalf("turn off: %d %s", resp2.StatusCode, body)
	}
}

package figma

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	domain "github.com/thisham/kodingin/internal/domain/figma"
)

type stubTransport func(*http.Request) (*http.Response, error)

func (f stubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestTokenSourceHeader(t *testing.T) {
	for _, tt := range []struct {
		key, wantName, wantValue string
		valid                    bool
	}{
		{"figd_abc", TokenHeader, "figd_abc", true},
		{"oauth-token", "Authorization", "Bearer oauth-token", true},
		{"  ", "", "", false},
	} {
		t.Run(tt.key, func(t *testing.T) {
			s := TokenSource{Key: tt.key}
			name, value := s.Header()
			if name != tt.wantName || value != tt.wantValue || s.Valid() != tt.valid {
				t.Fatalf("Header() = %q %q valid=%v", name, value, s.Valid())
			}
		})
	}
}

func TestClientGet(t *testing.T) {
	for _, tt := range []struct {
		name, path   string
		status       int
		body         string
		token        string
		wantErr      error
		wantPathPart string
	}{
		{"file", "/files/abc", 200, `{"name":"Design"}`, "figd_x", nil, "/files/abc"},
		{"nodes query", "/files/abc/nodes", 200, `{"nodes":{}}`, "figd_x", nil, "ids=0%3A1"},
		{"unauthorized", "/files/abc", 403, `{"message":"Invalid scope"}`, "figd_x", domain.ErrNoToken, ""},
		{"not found", "/files/abc", 404, `{"message":"not found"}`, "figd_x", domain.ErrNotFound, ""},
		{"rate limited", "/files/abc", 429, `{"message":"slow down"}`, "figd_x", domain.ErrRateLimit, ""},
		{"api error envelope", "/files/abc", 200, `{"error":true,"status":400,"message":"bad"}`, "figd_x", errors.New("x"), ""},
		{"server error", "/files/abc", 500, `{"message":"oops"}`, "figd_x", errors.New("x"), ""},
		{"invalid json", "/files/abc", 200, `not json`, "figd_x", errors.New("x"), ""},
		{"missing token", "/files/abc", 200, `{}`, "", domain.ErrNoToken, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var captured *http.Request
			c := New("", tt.token)
			c.SetHTTPClient(&http.Client{Transport: stubTransport(func(r *http.Request) (*http.Response, error) {
				captured = r
				return jsonResponse(tt.status, tt.body), nil
			})})
			c.base = "https://api.figma.test/v1"
			params := url.Values{}
			if tt.name == "nodes query" {
				params.Set("ids", "0:1")
			}
			_, err := c.get(context.Background(), tt.path, params)
			switch {
			case errors.Is(tt.wantErr, domain.ErrNoToken), errors.Is(tt.wantErr, domain.ErrNotFound), errors.Is(tt.wantErr, domain.ErrRateLimit):
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("error = %v, want %v", err, tt.wantErr)
				}
			case tt.wantErr != nil:
				if err == nil {
					t.Fatal("expected an error")
				}
			default:
				if err != nil {
					t.Fatalf("error = %v", err)
				}
			}
			if captured != nil {
				if !strings.Contains(captured.URL.String(), tt.wantPathPart) {
					t.Fatalf("url = %s, want part %q", captured.URL, tt.wantPathPart)
				}
				if got := captured.Header.Get(TokenHeader); got != "figd_x" {
					t.Fatalf("token header = %q", got)
				}
			}
		})
	}
}

func TestClientRepositoryPaths(t *testing.T) {
	for _, tt := range []struct {
		name, wantPath, wantQuery string
		call                      func(*Client) error
	}{
		{"file", "/v1/files/abc", "depth=2&version=v9", func(c *Client) error {
			_, err := c.File(context.Background(), domain.NodeQuery{File: "abc", Depth: 2, Version: "v9"})
			return err
		}},
		{"nodes", "/v1/files/abc/nodes", "depth=1&ids=0%3A1%2C12%3A34", func(c *Client) error {
			_, err := c.Nodes(context.Background(), domain.NodeQuery{File: "abc", IDs: []domain.NodeID{"0:1", "12:34"}, Depth: 1})
			return err
		}},
		{"versions", "/v1/files/abc/versions", "", func(c *Client) error {
			_, err := c.Versions(context.Background(), "abc")
			return err
		}},
		{"comments", "/v1/files/abc/comments", "", func(c *Client) error {
			_, err := c.Comments(context.Background(), "abc")
			return err
		}},
		{"meta", "/v1/files/abc/meta", "", func(c *Client) error {
			_, err := c.Meta(context.Background(), "abc")
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var captured *http.Request
			c := New("", "figd_x")
			c.SetHTTPClient(&http.Client{Transport: stubTransport(func(r *http.Request) (*http.Response, error) {
				captured = r
				return jsonResponse(200, `{"ok":true}`), nil
			})})
			if err := tt.call(c); err != nil {
				t.Fatal(err)
			}
			if captured.URL.Path != tt.wantPath || captured.URL.RawQuery != tt.wantQuery {
				t.Fatalf("request = %s, want %s?%s", captured.URL, tt.wantPath, tt.wantQuery)
			}
		})
	}
}

func TestClientImages(t *testing.T) {
	render := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png; charset=binary")
		_, _ = w.Write([]byte("PNGDATA"))
	}))
	defer render.Close()

	for _, tt := range []struct {
		name, body string
		status     int
		wantLen    int
		wantErr    bool
	}{
		{"success", `{"images":{"0:1":"` + render.URL + `"}}`, 200, 1, false},
		{"api error", `{"err":"invalid ids"}`, 200, 0, true},
		{"missing node", `{"images":{}}`, 200, 0, false},
		{"http failure", `{}`, 500, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := New("", "figd_x")
			// The API call goes through the injected transport; the render URL
			// in its response points at the httptest server.
			c.SetHTTPClient(&http.Client{Transport: stubTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.figma.test" {
					return jsonResponse(tt.status, tt.body), nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})})
			c.base = "https://api.figma.test/v1"
			out, err := c.Images(context.Background(), domain.ImageQuery{
				File: "abc", IDs: []domain.NodeID{"0:1"}, Format: domain.FormatPNG, Scale: 1,
			})
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(out) != tt.wantLen {
				t.Fatalf("renders = %d, want %d", len(out), tt.wantLen)
			}
			if tt.wantLen == 1 {
				if string(out[0].Data) != "PNGDATA" || out[0].MIME != "image/png" {
					t.Fatalf("render = %+v", out[0])
				}
			}
		})
	}
}

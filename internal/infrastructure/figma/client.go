// Package figma implements the domain figma.Repository port over the Figma
// REST API (https://api.figma.com/v1). It is read-only: design files are never
// modified.
package figma

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	domain "github.com/thisham/kodingin/internal/domain/figma"
)

const (
	DefaultBaseURL = "https://api.figma.com/v1"
	// TokenHeader is the personal-access-token header. OAuth bearer tokens are
	// also accepted by Figma; TokenSource decides which header to send.
	TokenHeader = "X-Figma-Token"
	maxResponse = 32 << 20
	maxImage    = 16 << 20
)

// TokenSource classifies a credential so the right header is used. Figma PATs
// start with "figd_"; OAuth tokens are sent as Bearer.
type TokenSource struct{ Key string }

func (t TokenSource) Header() (string, string) {
	if !t.Valid() {
		return "", ""
	}
	if strings.HasPrefix(t.Key, "figd_") {
		return TokenHeader, t.Key
	}
	return "Authorization", "Bearer " + t.Key
}

func (t TokenSource) Valid() bool { return strings.TrimSpace(t.Key) != "" }

// Client is the HTTP adapter. Use SetHTTPClient in tests to point at a stub.
type Client struct {
	base  string
	token TokenSource
	http  *http.Client
}

func New(baseURL, token string) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: TokenSource{Key: strings.TrimSpace(token)},
		http:  &http.Client{Timeout: 30 * time.Second},
	}
}

// SetHTTPClient swaps the transport (used by tests and by proxies).
func (c *Client) SetHTTPClient(h *http.Client) { c.http = h }

// HasToken reports whether a credential was configured.
func (c *Client) HasToken() bool { return c.token.Valid() }

// --- domain.Repository

func (c *Client) File(ctx context.Context, q domain.NodeQuery) (domain.Document, error) {
	params := url.Values{}
	if q.Depth > 0 {
		params.Set("depth", strconv.Itoa(q.Depth))
	}
	if q.Version != "" {
		params.Set("version", q.Version)
	}
	return c.get(ctx, "/files/"+q.File.String(), params)
}

func (c *Client) Nodes(ctx context.Context, q domain.NodeQuery) (domain.Document, error) {
	params := url.Values{}
	if len(q.IDs) > 0 {
		ids := make([]string, 0, len(q.IDs))
		for _, id := range q.IDs {
			ids = append(ids, id.String())
		}
		params.Set("ids", strings.Join(ids, ","))
	}
	if q.Depth > 0 {
		params.Set("depth", strconv.Itoa(q.Depth))
	}
	if q.Version != "" {
		params.Set("version", q.Version)
	}
	return c.get(ctx, "/files/"+q.File.String()+"/nodes", params)
}

func (c *Client) Versions(ctx context.Context, file domain.FileKey) (domain.Versions, error) {
	return c.get(ctx, "/files/"+file.String()+"/versions", nil)
}

func (c *Client) Comments(ctx context.Context, file domain.FileKey) (domain.Comments, error) {
	return c.get(ctx, "/files/"+file.String()+"/comments", nil)
}

func (c *Client) Meta(ctx context.Context, file domain.FileKey) (domain.FileMeta, error) {
	return c.get(ctx, "/files/"+file.String()+"/meta", nil)
}

// Images asks Figma for render URLs, then downloads raster bytes so the MCP
// client receives actual image content. SVG/PDF are textual formats; their
// contents are fetched as text too.
func (c *Client) Images(ctx context.Context, q domain.ImageQuery) ([]domain.Render, error) {
	params := url.Values{
		"ids":    {joinIDs(q.IDs)},
		"format": {q.Format.String()},
		"scale":  {strconv.FormatFloat(q.Scale, 'f', -1, 64)},
	}
	if q.Version != "" {
		params.Set("version", q.Version)
	}
	raw, err := c.get(ctx, "/images/"+q.File.String(), params)
	if err != nil {
		return nil, err
	}
	var env struct {
		Err    string            `json:"err"`
		Images map[string]string `json:"images"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("figma: unexpected images response: %w", err)
	}
	if env.Err != "" {
		return nil, fmt.Errorf("figma: images: %s", env.Err)
	}
	out := make([]domain.Render, 0, len(q.IDs))
	for _, id := range q.IDs {
		u, ok := env.Images[id.String()]
		if !ok || u == "" {
			// A missing render is not fatal: other nodes may still be useful.
			continue
		}
		data, mime, err := c.download(ctx, u, q.Format)
		if err != nil {
			return nil, fmt.Errorf("figma: download render %s: %w", id, err)
		}
		out = append(out, domain.Render{NodeID: id, URL: u, Data: data, MIME: mime})
	}
	return out, nil
}

func joinIDs(ids []domain.NodeID) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, id.String())
	}
	return strings.Join(parts, ",")
}

func (c *Client) download(ctx context.Context, rawURL string, format domain.ImageFormat) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("figma: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("figma: render http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImage))
	if err != nil {
		return nil, "", err
	}
	mime := resp.Header.Get("Content-Type")
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = strings.TrimSpace(mime[:i])
	}
	if mime == "" {
		mime = defaultMIME(format)
	}
	return data, mime, nil
}

func defaultMIME(f domain.ImageFormat) string {
	switch f {
	case domain.FormatSVG:
		return "image/svg+xml"
	case domain.FormatPDF:
		return "application/pdf"
	case domain.FormatJPG:
		return "image/jpeg"
	default:
		return "image/png"
	}
}

// get performs an authenticated GET and maps HTTP failures onto domain errors.
func (c *Client) get(ctx context.Context, path string, params url.Values) (json.RawMessage, error) {
	if !c.token.Valid() {
		return nil, domain.ErrNoToken
	}
	u := c.base + path
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("figma request: %w", err)
	}
	name, value := c.token.Header()
	req.Header.Set(name, value)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("figma request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, fmt.Errorf("figma: read response: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		// Figma sometimes returns {"error":true,...} with 200; handled below.
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("%w: http %d %s", domain.ErrNoToken, resp.StatusCode, message(raw))
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s", domain.ErrNotFound, path)
	case http.StatusTooManyRequests:
		return nil, fmt.Errorf("%w: %s", domain.ErrRateLimit, message(raw))
	default:
		return nil, fmt.Errorf("figma http %d: %s", resp.StatusCode, message(raw))
	}
	var envelope struct {
		Error   bool   `json:"error"`
		Status  int    `json:"status"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Error {
		return nil, fmt.Errorf("figma api %d: %s", envelope.Status, envelope.Message)
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("figma: unexpected response from %s", path)
	}
	return json.RawMessage(raw), nil
}

func message(raw []byte) string {
	var e struct {
		Message string `json:"message"`
		Err     string `json:"err"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Message != "" {
			return e.Message
		}
		if e.Err != "" {
			return e.Err
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

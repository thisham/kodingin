// Package application holds use cases. FigmaService orchestrates the figma
// domain port; it knows nothing about HTTP, MCP or the Figma wire format.
package application

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/thisham/kodingin/internal/domain/figma"
)

// MaxFigmaBytes caps a JSON tool result. Large design files can be tens of MB;
// MCP clients feed results into a model context, so unbounded payloads are a
// foot-gun. Callers can narrow a request with node ids or depth instead.
const MaxFigmaBytes = 512 << 10

// FigmaService is the use case behind the MCP tools.
type FigmaService struct {
	repo figma.Repository
	// maxBytes bounds JSON results; overridable in tests.
	maxBytes int
}

func NewFigmaService(repo figma.Repository) *FigmaService {
	return &FigmaService{repo: repo, maxBytes: MaxFigmaBytes}
}

// SetMaxBytes overrides the JSON result limit. Non-positive values restore the
// default; it exists mostly for tests and small deployments.
func (s *FigmaService) SetMaxBytes(n int) {
	if n <= 0 {
		n = MaxFigmaBytes
	}
	s.maxBytes = n
}

// GetFile returns the full document, optionally at a version and/or depth.
func (s *FigmaService) GetFile(ctx context.Context, ref string, depth int, version string) (json.RawMessage, error) {
	file, err := figma.ParseFileRef(ref)
	if err != nil {
		return nil, err
	}
	q := figma.NodeQuery{File: file, Depth: depth, Version: version}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	doc, err := s.repo.File(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("get figma file: %w", err)
	}
	return s.bound(doc)
}

// GetNodes returns selected nodes, or the whole file when ids is empty.
func (s *FigmaService) GetNodes(ctx context.Context, ref string, ids []string, depth int, version string) (json.RawMessage, error) {
	file, err := figma.ParseFileRef(ref)
	if err != nil {
		return nil, err
	}
	parsed, err := parseNodeIDs(ids)
	if err != nil {
		return nil, err
	}
	q := figma.NodeQuery{File: file, IDs: parsed, Depth: depth, Version: version}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if len(q.IDs) == 0 {
		doc, err := s.repo.File(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("get figma file: %w", err)
		}
		return s.bound(doc)
	}
	doc, err := s.repo.Nodes(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("get figma nodes: %w", err)
	}
	return s.bound(doc)
}

// GetImages renders nodes. scale defaults to 1 when zero.
func (s *FigmaService) GetImages(ctx context.Context, ref string, ids []string, format string, scale float64, version string) ([]figma.Render, error) {
	file, err := figma.ParseFileRef(ref)
	if err != nil {
		return nil, err
	}
	parsed, err := parseNodeIDs(ids)
	if err != nil {
		return nil, err
	}
	f, err := figma.ParseImageFormat(format)
	if err != nil {
		return nil, err
	}
	if scale == 0 {
		scale = 1
	}
	q := figma.ImageQuery{File: file, IDs: parsed, Format: f, Scale: scale, Version: version}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	out, err := s.repo.Images(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("render figma images: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("render figma images: no images returned for %d nodes", len(parsed))
	}
	return out, nil
}

func (s *FigmaService) GetVersions(ctx context.Context, ref string) (json.RawMessage, error) {
	file, err := figma.ParseFileRef(ref)
	if err != nil {
		return nil, err
	}
	out, err := s.repo.Versions(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("get figma versions: %w", err)
	}
	return s.bound(out)
}

func (s *FigmaService) GetComments(ctx context.Context, ref string) (json.RawMessage, error) {
	file, err := figma.ParseFileRef(ref)
	if err != nil {
		return nil, err
	}
	out, err := s.repo.Comments(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("get figma comments: %w", err)
	}
	return s.bound(out)
}

func (s *FigmaService) GetMeta(ctx context.Context, ref string) (json.RawMessage, error) {
	file, err := figma.ParseFileRef(ref)
	if err != nil {
		return nil, err
	}
	out, err := s.repo.Meta(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("get figma file metadata: %w", err)
	}
	return s.bound(out)
}

func parseNodeIDs(ids []string) ([]figma.NodeID, error) {
	out := make([]figma.NodeID, 0, len(ids))
	for _, raw := range ids {
		id, err := figma.NewNodeID(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// bound compacts JSON and refuses oversized payloads with an actionable error.
func (s *FigmaService) bound(doc json.RawMessage) (json.RawMessage, error) {
	if len(doc) == 0 {
		return nil, fmt.Errorf("figma returned an empty document")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, doc); err != nil {
		return nil, fmt.Errorf("figma returned invalid JSON: %w", err)
	}
	data := json.RawMessage(compact.Bytes())
	if len(data) > s.maxBytes {
		return nil, fmt.Errorf("figma response is %d bytes (limit %d); request specific node ids or set a smaller depth", len(data), s.maxBytes)
	}
	return data, nil
}

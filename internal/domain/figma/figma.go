// Package figma describes the read-only Figma capabilities exposed to MCP
// clients. It is a domain port: HTTP, JSON and MCP types do not belong here.
package figma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Domain errors. Adapters must map upstream failures onto these so clients can
// act on them without knowing the transport.
var (
	ErrNoToken   = errors.New("figma access token missing or rejected")
	ErrRateLimit = errors.New("figma rate limit exceeded")
	ErrNotFound  = errors.New("figma resource not found")
)

// NodeID is a Figma node identifier such as "12:34". The API uses colons in
// path segments, so IDs are validated before they reach an adapter.
type NodeID string

func NewNodeID(s string) (NodeID, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("node id is required")
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == ':' || r == '-' || r == '_') {
			return "", fmt.Errorf("invalid node id %q", s)
		}
	}
	return NodeID(s), nil
}

func (n NodeID) String() string { return string(n) }

// FileKey is the key from a Figma file URL, e.g. "n6qZkxn5TbN8RRshYdAeNo".
type FileKey string

func NewFileKey(s string) (FileKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("file key is required")
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_') {
			return "", fmt.Errorf("invalid file key %q", s)
		}
	}
	if len(s) > 128 {
		return "", fmt.Errorf("file key is too long: %d characters", len(s))
	}
	return FileKey(s), nil
}

func (f FileKey) String() string { return string(f) }

// FileRef accepts either a bare file key or a Figma URL and extracts the key.
// Supporting URLs is important: MCP clients usually paste the link they have.
func ParseFileRef(ref string) (FileKey, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("file key or Figma URL is required")
	}
	if strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://") {
		u, err := url.Parse(ref)
		if err != nil {
			return "", fmt.Errorf("invalid Figma URL: %w", err)
		}
		if u.Host != "www.figma.com" && u.Host != "figma.com" {
			return "", fmt.Errorf("not a Figma URL: %q", ref)
		}
		// /file/<key>/... , /design/<key>/... , /proto/<key>/...
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 || (parts[0] != "file" && parts[0] != "design" && parts[0] != "proto") {
			return "", fmt.Errorf("Figma URL has no file key: %q", ref)
		}
		ref = parts[1]
	}
	return NewFileKey(ref)
}

// ImageFormat is an export format supported by the Figma image endpoint.
type ImageFormat string

const (
	FormatPNG ImageFormat = "png"
	FormatJPG ImageFormat = "jpg"
	FormatSVG ImageFormat = "svg"
	FormatPDF ImageFormat = "pdf"
)

func ParseImageFormat(s string) (ImageFormat, error) {
	switch f := ImageFormat(strings.ToLower(strings.TrimSpace(s))); f {
	case FormatPNG, FormatJPG, FormatSVG, FormatPDF:
		return f, nil
	case "":
		return FormatPNG, nil
	default:
		return "", fmt.Errorf("unsupported image format %q (use png, jpg, svg or pdf)", s)
	}
}

func (f ImageFormat) String() string { return string(f) }

// NodeQuery scopes a file or node request.
type NodeQuery struct {
	File FileKey
	IDs  []NodeID
	// Depth limits subtree traversal. Zero means the whole subtree; negative is
	// rejected by Validate.
	Depth int
	// Version pins the request to a historical version id.
	Version string
}

func (q NodeQuery) Validate() error {
	if q.File == "" {
		return errors.New("file key is required")
	}
	if q.Depth < 0 {
		return errors.New("depth cannot be negative")
	}
	if len(q.IDs) > 100 {
		return fmt.Errorf("too many node ids: %d (max 100)", len(q.IDs))
	}
	return nil
}

// ImageQuery describes an image render request.
type ImageQuery struct {
	File    FileKey
	IDs     []NodeID
	Format  ImageFormat
	Scale   float64
	Version string
}

func (q ImageQuery) Validate() error {
	if q.File == "" {
		return errors.New("file key is required")
	}
	if len(q.IDs) == 0 {
		return errors.New("at least one node id is required")
	}
	if len(q.IDs) > 100 {
		return fmt.Errorf("too many node ids: %d (max 100)", len(q.IDs))
	}
	if q.Scale < 0.01 || q.Scale > 4 {
		return fmt.Errorf("scale %g is out of range (0.01-4)", q.Scale)
	}
	if q.Version != "" && !isVersionID(q.Version) {
		return fmt.Errorf("invalid version id %q", q.Version)
	}
	return nil
}

func isVersionID(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_') {
			return false
		}
	}
	return len(s) > 0 && len(s) <= 128
}

// Render is one rendered node. Data is empty for SVG/PDF; URL points at the
// downloaded bytes for raster formats.
type Render struct {
	NodeID NodeID
	URL    string
	Data   []byte
	MIME   string
}

// Document is raw Figma JSON. Keeping it as JSON preserves the API's full node
// tree without coupling the domain to Figma's evolving schema.
type Document = json.RawMessage

// Versions is the raw version history payload.
type Versions = json.RawMessage

// Comments is the raw comments payload.
type Comments = json.RawMessage

// FileMeta is the raw file metadata payload.
type FileMeta = json.RawMessage

// Repository is the port implemented by the Figma HTTP adapter.
type Repository interface {
	// File returns the complete file document.
	File(ctx context.Context, q NodeQuery) (Document, error)
	// Nodes returns selected nodes (or the whole file when no IDs are given).
	Nodes(ctx context.Context, q NodeQuery) (Document, error)
	// Images renders nodes and downloads raster bytes where applicable.
	Images(ctx context.Context, q ImageQuery) ([]Render, error)
	// Versions returns the file's version history.
	Versions(ctx context.Context, file FileKey) (Versions, error)
	// Comments returns the file's comments.
	Comments(ctx context.Context, file FileKey) (Comments, error)
	// Meta returns file metadata without the document tree.
	Meta(ctx context.Context, file FileKey) (FileMeta, error)
}

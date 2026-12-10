// Package mcp is the delivery adapter that exposes Figma capabilities over the
// Model Context Protocol. It translates MCP tool calls into application use
// cases; the domain knows nothing about MCP.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/version"
)

// FigmaServer adapts a FigmaService to an MCP server.
type FigmaServer struct {
	service *application.FigmaService
	server  *mcp.Server
}

// NewFigmaServer registers all read-only Figma tools. The returned *mcp.Server
// can be run over stdio or streamable HTTP by the composition root.
func NewFigmaServer(service *application.FigmaService) *FigmaServer {
	s := &FigmaServer{service: service}
	s.server = mcp.NewServer(&mcp.Implementation{
		Name:    "kodingin-figma",
		Title:   "Figma (kodingin)",
		Version: strings.TrimSpace(version.Current),
	}, &mcp.ServerOptions{
		Instructions: "Read-only access to Figma files via the Figma REST API. " +
			"Pass a file key or a Figma file/design URL. Use figma_get_nodes with node ids and a small depth for large files.",
	})
	s.register()
	return s
}

func (s *FigmaServer) Server() *mcp.Server { return s.server }

// readOnly annotates every tool: the server never writes to Figma.
func readOnly() *mcp.ToolAnnotations {
	openWorld := true
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld}
}

// textResult turns a JSON payload into one MCP text content block. Tool errors
// are returned as Go errors so the SDK marks the result isError=true and the
// model can see and self-correct.
func textResult(doc json.RawMessage) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: string(doc)},
	}}, nil, nil
}

type fileArgs struct {
	File    string `json:"file" jsonschema:"Figma file key or file/design URL (required)"`
	Depth   int    `json:"depth,omitempty" jsonschema:"Maximum tree depth to return; omit for the full document"`
	Version string `json:"version,omitempty" jsonschema:"Historical version id; omit for the latest"`
}

type nodesArgs struct {
	File    string   `json:"file" jsonschema:"Figma file key or file/design URL (required)"`
	IDs     []string `json:"ids,omitempty" jsonschema:"Node ids such as 0:1 or 12:34; omit to fetch the whole file"`
	Depth   int      `json:"depth,omitempty" jsonschema:"Maximum tree depth below each node"`
	Version string   `json:"version,omitempty" jsonschema:"Historical version id; omit for the latest"`
}

type imagesArgs struct {
	File    string   `json:"file" jsonschema:"Figma file key or file/design URL (required)"`
	IDs     []string `json:"ids" jsonschema:"Node ids to render (required, max 100)"`
	Format  string   `json:"format,omitempty" jsonschema:"Export format: png (default), jpg, svg or pdf"`
	Scale   float64  `json:"scale,omitempty" jsonschema:"Scale factor 0.01-4; defaults to 1 (ignored for svg/pdf)"`
	Version string   `json:"version,omitempty" jsonschema:"Historical version id; omit for the latest"`
}

func (s *FigmaServer) register() {
	mcp.AddTool(s.server, &mcp.Tool{
		Name:        "figma_get_file",
		Annotations: readOnly(),
		Description: "Get the full Figma file document (pages, frames, nodes, components, styles) as JSON.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a fileArgs) (*mcp.CallToolResult, any, error) {
		doc, err := s.service.GetFile(ctx, a.File, a.Depth, a.Version)
		if err != nil {
			return nil, nil, err
		}
		return textResult(doc)
	})

	mcp.AddTool(s.server, &mcp.Tool{
		Name:        "figma_get_nodes",
		Annotations: readOnly(),
		Description: "Get specific Figma nodes as JSON. Prefer this over the whole file: pass node ids and a small depth to keep responses bounded.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a nodesArgs) (*mcp.CallToolResult, any, error) {
		doc, err := s.service.GetNodes(ctx, a.File, a.IDs, a.Depth, a.Version)
		if err != nil {
			return nil, nil, err
		}
		return textResult(doc)
	})

	mcp.AddTool(s.server, &mcp.Tool{
		Name:        "figma_get_images",
		Annotations: readOnly(),
		Description: "Render Figma nodes as images. Raster formats (png/jpg) return image content; svg/pdf return the exported text.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a imagesArgs) (*mcp.CallToolResult, any, error) {
		renders, err := s.service.GetImages(ctx, a.File, a.IDs, a.Format, a.Scale, a.Version)
		if err != nil {
			return nil, nil, err
		}
		content := make([]mcp.Content, 0, len(renders))
		for _, r := range renders {
			if r.MIME == "image/png" || r.MIME == "image/jpeg" {
				content = append(content, &mcp.ImageContent{Data: r.Data, MIMEType: r.MIME})
				continue
			}
			// SVG/PDF exports are text; present them as text with a header so
			// the model knows which node it belongs to.
			content = append(content, &mcp.TextContent{Text: fmt.Sprintf("node %s (%s, %s):\n%s", r.NodeID, r.MIME, r.URL, string(r.Data))})
		}
		return &mcp.CallToolResult{Content: content}, nil, nil
	})

	mcp.AddTool(s.server, &mcp.Tool{
		Name:        "figma_get_versions",
		Annotations: readOnly(),
		Description: "List a Figma file's version history (ids, timestamps, labels, descriptions).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		File string `json:"file" jsonschema:"Figma file key or file/design URL (required)"`
	}) (*mcp.CallToolResult, any, error) {
		doc, err := s.service.GetVersions(ctx, a.File)
		if err != nil {
			return nil, nil, err
		}
		return textResult(doc)
	})

	mcp.AddTool(s.server, &mcp.Tool{
		Name:        "figma_get_comments",
		Annotations: readOnly(),
		Description: "List comments left on a Figma file.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		File string `json:"file" jsonschema:"Figma file key or file/design URL (required)"`
	}) (*mcp.CallToolResult, any, error) {
		doc, err := s.service.GetComments(ctx, a.File)
		if err != nil {
			return nil, nil, err
		}
		return textResult(doc)
	})

	mcp.AddTool(s.server, &mcp.Tool{
		Name:        "figma_get_meta",
		Annotations: readOnly(),
		Description: "Get Figma file metadata (name, last modified, thumbnail, version, role) without the document tree.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a struct {
		File string `json:"file" jsonschema:"Figma file key or file/design URL (required)"`
	}) (*mcp.CallToolResult, any, error) {
		doc, err := s.service.GetMeta(ctx, a.File)
		if err != nil {
			return nil, nil, err
		}
		return textResult(doc)
	})
}

// ToolNames lists the registered tools, kept here so tests and documentation
// can assert the public surface without duplicating strings.
func ToolNames() []string {
	return []string{
		"figma_get_file", "figma_get_nodes", "figma_get_images",
		"figma_get_versions", "figma_get_comments", "figma_get_meta",
	}
}

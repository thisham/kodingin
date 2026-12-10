package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/figma"
)

type stubRepo struct {
	doc    string
	images []figma.Render
	err    error
}

func (s *stubRepo) File(context.Context, figma.NodeQuery) (figma.Document, error) {
	return json.RawMessage(s.doc), s.err
}
func (s *stubRepo) Nodes(context.Context, figma.NodeQuery) (figma.Document, error) {
	return json.RawMessage(s.doc), s.err
}
func (s *stubRepo) Images(context.Context, figma.ImageQuery) ([]figma.Render, error) {
	return s.images, s.err
}
func (s *stubRepo) Versions(context.Context, figma.FileKey) (figma.Versions, error) {
	return json.RawMessage(s.doc), s.err
}
func (s *stubRepo) Comments(context.Context, figma.FileKey) (figma.Comments, error) {
	return json.RawMessage(s.doc), s.err
}
func (s *stubRepo) Meta(context.Context, figma.FileKey) (figma.FileMeta, error) {
	return json.RawMessage(s.doc), s.err
}

func connect(t *testing.T, repo *stubRepo) *sdk.ClientSession {
	t.Helper()
	server := NewFigmaServer(application.NewFigmaService(repo)).Server()
	clientTransport, serverTransport := sdk.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client"}, nil)
	cs, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestListTools(t *testing.T) {
	cs := connect(t, &stubRepo{doc: `{}`})
	var got []string
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, tool.Name)
		if tool.InputSchema == nil {
			t.Errorf("tool %s has no input schema", tool.Name)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s is not annotated read-only", tool.Name)
		}
	}
	want := ToolNames()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		// Tools are listed in registration order, but compare as sets to be safe.
		if len(got) != len(want) {
			t.Fatalf("tools = %v, want %v", got, want)
		}
		set := map[string]bool{}
		for _, w := range want {
			set[w] = true
		}
		for _, g := range got {
			if !set[g] {
				t.Fatalf("unexpected tool %q", g)
			}
		}
	}
}

func TestCallTools(t *testing.T) {
	for _, tt := range []struct {
		name, tool, wantText string
		args                 map[string]any
		doc                  string
		images               []figma.Render
		repoErr              error
		wantErr              bool
	}{
		{
			name: "get file", tool: "figma_get_file", doc: `{"name":"Design"}`,
			args: map[string]any{"file": "abc"}, wantText: `{"name":"Design"}`,
		},
		{
			name: "get file from url", tool: "figma_get_file", doc: `{"name":"Design"}`,
			args: map[string]any{"file": "https://www.figma.com/design/abc/My-Design"}, wantText: `{"name":"Design"}`,
		},
		{
			name: "get nodes", tool: "figma_get_nodes", doc: `{"nodes":{}}`,
			args: map[string]any{"file": "abc", "ids": []any{"0:1"}, "depth": 2}, wantText: `{"nodes":{}}`,
		},
		{
			name: "get versions", tool: "figma_get_versions", doc: `{"versions":[]}`,
			args: map[string]any{"file": "abc"}, wantText: `{"versions":[]}`,
		},
		{
			name: "get comments", tool: "figma_get_comments", doc: `{"comments":[]}`,
			args: map[string]any{"file": "abc"}, wantText: `{"comments":[]}`,
		},
		{
			name: "get meta", tool: "figma_get_meta", doc: `{"name":"Design"}`,
			args: map[string]any{"file": "abc"}, wantText: `{"name":"Design"}`,
		},
		{
			name: "missing required file", tool: "figma_get_file", doc: `{}`,
			args: map[string]any{}, wantErr: true,
		},
		{
			name: "repo failure", tool: "figma_get_file", doc: `{}`, repoErr: errors.New("boom"),
			args: map[string]any{"file": "abc"}, wantErr: true,
		},
		{
			name: "image content", tool: "figma_get_images",
			args:     map[string]any{"file": "abc", "ids": []any{"0:1"}, "format": "png"},
			images:   []figma.Render{{NodeID: "0:1", Data: []byte("PNGDATA"), MIME: "image/png"}},
			wantText: "", // asserted separately as image content
		},
		{
			name: "svg as text", tool: "figma_get_images",
			args:     map[string]any{"file": "abc", "ids": []any{"0:1"}, "format": "svg"},
			images:   []figma.Render{{NodeID: "0:1", Data: []byte("<svg/>"), MIME: "image/svg+xml", URL: "https://s3.example/x.svg"}},
			wantText: "<svg/>",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cs := connect(t, &stubRepo{doc: tt.doc, images: tt.images, err: tt.repoErr})
			res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tt.tool, Arguments: tt.args})
			if tt.wantErr {
				// Invalid arguments are rejected as a protocol error by the SDK;
				// upstream/tool failures come back as isError=true results.
				if err == nil && !res.IsError {
					t.Fatalf("expected a failed call, got %+v", res)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError {
				t.Fatalf("unexpected tool error: %+v", res.Content)
			}
			if len(res.Content) == 0 {
				t.Fatal("no content returned")
			}
			switch c := res.Content[0].(type) {
			case *sdk.ImageContent:
				if tt.tool != "figma_get_images" || string(c.Data) != "PNGDATA" || c.MIMEType != "image/png" {
					t.Fatalf("image content = %+v", c)
				}
			case *sdk.TextContent:
				if !strings.Contains(c.Text, tt.wantText) {
					t.Fatalf("text = %q, want to contain %q", c.Text, tt.wantText)
				}
			default:
				t.Fatalf("unexpected content type %T", c)
			}
		})
	}
}

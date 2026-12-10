package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/thisham/kodingin/internal/domain/figma"
)

// fakeRepo records the last query and returns canned payloads.
type fakeRepo struct {
	doc      string
	err      error
	images   []figma.Render
	lastFile figma.FileKey
	lastNode figma.NodeQuery
	lastImg  figma.ImageQuery
	fileQ    figma.NodeQuery
	calls    []string
}

func (f *fakeRepo) File(_ context.Context, q figma.NodeQuery) (figma.Document, error) {
	f.calls = append(f.calls, "file")
	f.lastNode, f.fileQ = q, q
	return json.RawMessage(f.doc), f.err
}
func (f *fakeRepo) Nodes(_ context.Context, q figma.NodeQuery) (figma.Document, error) {
	f.calls = append(f.calls, "nodes")
	f.lastNode = q
	return json.RawMessage(f.doc), f.err
}
func (f *fakeRepo) Images(_ context.Context, q figma.ImageQuery) ([]figma.Render, error) {
	f.calls = append(f.calls, "images")
	f.lastImg = q
	return f.images, f.err
}
func (f *fakeRepo) Versions(_ context.Context, file figma.FileKey) (figma.Versions, error) {
	f.calls = append(f.calls, "versions")
	f.lastFile = file
	return json.RawMessage(f.doc), f.err
}
func (f *fakeRepo) Comments(_ context.Context, file figma.FileKey) (figma.Comments, error) {
	f.calls = append(f.calls, "comments")
	f.lastFile = file
	return json.RawMessage(f.doc), f.err
}
func (f *fakeRepo) Meta(_ context.Context, file figma.FileKey) (figma.FileMeta, error) {
	f.calls = append(f.calls, "meta")
	f.lastFile = file
	return json.RawMessage(f.doc), f.err
}

func TestFigmaServiceGetFile(t *testing.T) {
	for _, tt := range []struct {
		name, ref, doc string
		depth          int
		version        string
		repoErr        error
		wantErr        bool
		wantFile       string
	}{
		{"bare key", "abc", `{"name":"Design"}`, 0, "", nil, false, "abc"},
		{"url with depth and version", "https://www.figma.com/design/abc/X", `{ "a" : 1 }`, 2, "v1", nil, false, "abc"},
		{"bad ref", "https://evil.example/file/abc", `{}`, 0, "", nil, true, ""},
		{"bad depth", "abc", `{}`, -1, "", nil, true, ""},
		{"repo failure", "abc", `{}`, 0, "", errors.New("boom"), true, "abc"},
		{"invalid json", "abc", `not json`, 0, "", nil, true, "abc"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &fakeRepo{doc: tt.doc, err: tt.repoErr}
			doc, err := NewFigmaService(repo).GetFile(context.Background(), tt.ref, tt.depth, tt.version)
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetFile error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if repo.lastNode.File.String() != tt.wantFile || repo.lastNode.Depth != tt.depth || repo.lastNode.Version != tt.version {
				t.Fatalf("query = %+v", repo.lastNode)
			}
			if !json.Valid(doc) {
				t.Fatalf("result is not compact JSON: %q", doc)
			}
		})
	}
}

func TestFigmaServiceGetNodes(t *testing.T) {
	for _, tt := range []struct {
		name, ref string
		ids       []string
		wantCall  string
		wantErr   bool
	}{
		{"with ids", "abc", []string{"0:1", "12:34"}, "nodes", false},
		{"no ids falls back to file", "abc", nil, "file", false},
		{"url ref", "https://www.figma.com/file/abc/X", []string{"0:1"}, "nodes", false},
		{"invalid id", "abc", []string{"0:1/.."}, "", true},
		{"empty id", "abc", []string{""}, "", true},
		{"bad ref", "", []string{"0:1"}, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &fakeRepo{doc: `{"nodes":{}}`}
			_, err := NewFigmaService(repo).GetNodes(context.Background(), tt.ref, tt.ids, 1, "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetNodes error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(repo.calls) != 1 || repo.calls[0] != tt.wantCall {
				t.Fatalf("calls = %v, want %q", repo.calls, tt.wantCall)
			}
			if len(repo.lastNode.IDs) != len(tt.ids) {
				t.Fatalf("ids = %v, want %d", repo.lastNode.IDs, len(tt.ids))
			}
		})
	}
}

func TestFigmaServiceGetImages(t *testing.T) {
	for _, tt := range []struct {
		name, format string
		scale        float64
		images       []figma.Render
		wantErr      bool
		wantFormat   figma.ImageFormat
		wantScale    float64
	}{
		{"defaults", "", 0, []figma.Render{{NodeID: "0:1"}}, false, figma.FormatPNG, 1},
		{"explicit", "SVG", 2, []figma.Render{{NodeID: "0:1"}}, false, figma.FormatSVG, 2},
		{"bad format", "gif", 1, nil, true, "", 0},
		{"no ids", "png", 1, nil, true, "", 0},
		{"no renders", "png", 1, nil, true, "", 0},
		{"bad scale", "png", 9, nil, true, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &fakeRepo{images: tt.images}
			ids := []string{"0:1"}
			if tt.name == "no ids" {
				ids = nil
			}
			out, err := NewFigmaService(repo).GetImages(context.Background(), "abc", ids, tt.format, tt.scale, "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetImages error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if repo.lastImg.Format != tt.wantFormat || repo.lastImg.Scale != tt.wantScale {
				t.Fatalf("query = %+v", repo.lastImg)
			}
			if len(out) != 1 {
				t.Fatalf("renders = %d", len(out))
			}
		})
	}
}

func TestFigmaServiceBound(t *testing.T) {
	for _, tt := range []struct {
		name  string
		doc   string
		limit int
		want  string
		err   bool
	}{
		{"compacts whitespace", "{ \"a\" : [ 1, 2 ] }", 0, `{"a":[1,2]}`, false},
		{"oversized", `{"a":"` + strings.Repeat("x", 100) + `"}`, 50, "", true},
		{"invalid json", "nope", 0, "", true},
		{"empty", "", 0, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := NewFigmaService(&fakeRepo{doc: tt.doc})
			if tt.limit > 0 {
				s.SetMaxBytes(tt.limit)
			}
			got, err := s.GetMeta(context.Background(), "abc")
			if (err != nil) != tt.err {
				t.Fatalf("error = %v, wantErr %v", err, tt.err)
			}
			if string(got) != tt.want {
				t.Fatalf("result = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFigmaServiceOtherEndpoints(t *testing.T) {
	for _, name := range []string{"versions", "comments", "meta"} {
		t.Run(name, func(t *testing.T) {
			repo := &fakeRepo{doc: `{"ok":true}`}
			s := NewFigmaService(repo)
			var err error
			switch name {
			case "versions":
				_, err = s.GetVersions(context.Background(), "https://www.figma.com/file/abc/X")
			case "comments":
				_, err = s.GetComments(context.Background(), "abc")
			case "meta":
				_, err = s.GetMeta(context.Background(), "abc")
			}
			if err != nil {
				t.Fatal(err)
			}
			if repo.lastFile.String() != "abc" {
				t.Fatalf("file = %q", repo.lastFile)
			}
			if len(repo.calls) != 1 || repo.calls[0] != name {
				t.Fatalf("calls = %v", repo.calls)
			}
		})
	}
}

package figma

import (
	"strings"
	"testing"
)

func TestParseFileRef(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
		wantErr        bool
	}{
		{"bare key", "n6qZkxn5TbN8RRshYdAeNo", "n6qZkxn5TbN8RRshYdAeNo", false},
		{"trimmed key", "  abcDEF_123  ", "abcDEF_123", false},
		{"file url", "https://www.figma.com/file/AbC123/My-Design?node-id=0%3A1", "AbC123", false},
		{"design url", "https://figma.com/design/AbC123/My-Design", "AbC123", false},
		{"proto url", "https://www.figma.com/proto/AbC123/Prototype", "AbC123", false},
		{"empty", "", "", true},
		{"url without key", "https://www.figma.com/file/", "", true},
		{"wrong host", "https://evil.example/file/AbC123/x", "", true},
		{"non file path", "https://www.figma.com/community/AbC123", "", true},
		{"invalid chars in key", "abc/../../etc", "", true},
		{"too long", strings.Repeat("a", 129), "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseFileRef(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseFileRef(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if got.String() != tt.want {
				t.Fatalf("ParseFileRef(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNewNodeID(t *testing.T) {
	for _, tt := range []struct {
		in      string
		wantErr bool
	}{
		{"0:1", false},
		{"12:34", false},
		{"1-2_3", false},
		{"  8:9  ", false},
		{"", true},
		{"0:1/../2", true},
		{"0:1,2:3", true},
		{"0:1?x=1", true},
	} {
		t.Run(tt.in, func(t *testing.T) {
			_, err := NewNodeID(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NewNodeID(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
		})
	}
}

func TestParseImageFormat(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		wantErr  bool
	}{
		{"", "png", false},
		{"png", "png", false},
		{"JPG", "jpg", false},
		{"svg", "svg", false},
		{"pdf", "pdf", false},
		{"gif", "", true},
		{" png ", "png", false},
	} {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseImageFormat(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseImageFormat(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if got.String() != tt.want {
				t.Fatalf("ParseImageFormat(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNodeQueryValidate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		q       NodeQuery
		wantErr bool
	}{
		{"valid", NodeQuery{File: "abc"}, false},
		{"no file", NodeQuery{}, true},
		{"negative depth", NodeQuery{File: "abc", Depth: -1}, true},
		{"version", NodeQuery{File: "abc", Version: "123"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.q.Validate(); (err != nil) != tt.wantErr {
				t.Fatalf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestImageQueryValidate(t *testing.T) {
	ids := make([]NodeID, 101)
	for i := range ids {
		ids[i] = "1:1"
	}
	for _, tt := range []struct {
		name    string
		q       ImageQuery
		wantErr bool
	}{
		{"valid", ImageQuery{File: "abc", IDs: []NodeID{"0:1"}, Scale: 1}, false},
		{"no file", ImageQuery{IDs: []NodeID{"0:1"}, Scale: 1}, true},
		{"no ids", ImageQuery{File: "abc", Scale: 1}, true},
		{"scale zero", ImageQuery{File: "abc", IDs: []NodeID{"0:1"}}, true},
		{"scale too high", ImageQuery{File: "abc", IDs: []NodeID{"0:1"}, Scale: 5}, true},
		{"too many ids", ImageQuery{File: "abc", IDs: ids, Scale: 1}, true},
		{"bad version", ImageQuery{File: "abc", IDs: []NodeID{"0:1"}, Scale: 1, Version: "1/2"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.q.Validate(); (err != nil) != tt.wantErr {
				t.Fatalf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

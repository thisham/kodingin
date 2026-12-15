package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceReadFile(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	w := Workspace{Sandbox{Root: root}}

	data, exists, trunc, err := w.ReadFile("a.txt", 5)
	if err != nil || !exists || !trunc || string(data) != "hello" {
		t.Fatalf("capped read = %q %v %v %v", data, exists, trunc, err)
	}
	if _, exists, _, err := w.ReadFile("missing.txt", 10); err != nil || exists {
		t.Fatalf("missing file: exists=%v err=%v", exists, err)
	}
	for _, bad := range []string{"../x", "link", "dir"} {
		if _, _, _, err := w.ReadFile(bad, 10); err == nil {
			t.Errorf("ReadFile(%q) succeeded, want refusal", bad)
		}
	}
}

func TestWorkspaceRel(t *testing.T) {
	root := t.TempDir()
	w := Workspace{Sandbox{Root: root}}
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"a/b.go", "a/b.go", true},
		{"./a/../c.go", "c.go", true},
		{filepath.Join(root, "d", "e.go"), "d/e.go", true},
		{"../escape", "", false},
		{".", "", false},
	}
	for _, tt := range tests {
		got, err := w.Rel(tt.in)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("Rel(%q) = %q, %v; want %q ok=%v", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

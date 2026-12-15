package tools

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Workspace reads files inside the sandbox for remote clients: change
// tracking, diffs, downloads and previews. Unlike the agent's tools it also
// refuses a symlink that leads outside the root, because its callers are
// network clients rather than the model.
type Workspace struct{ Sandbox }

// Rel turns p (relative to the root, or absolute inside it) into a clean
// root-relative path with forward slashes.
func (w Workspace) Rel(p string) (string, error) {
	abs, err := w.resolve(p)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(w.Root, abs)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return "", errors.New("path names the workspace root, not a file")
	}
	return filepath.ToSlash(rel), nil
}

// ReadFile reads at most max bytes of rel. A missing file is not an error:
// exists is false. Directories, devices and escaping symlinks are refused.
func (w Workspace) ReadFile(rel string, max int64) (data []byte, exists, truncated bool, err error) {
	f, err := w.Open(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, true, false, err
	}
	if int64(len(data)) > max {
		return data[:max], true, true, nil
	}
	return data, true, false, nil
}

// Open opens a regular file inside the root for reading.
func (w Workspace) Open(rel string) (*os.File, error) {
	if strings.ContainsRune(rel, 0) {
		return nil, errors.New("invalid path")
	}
	abs, err := w.resolve(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(w.Root)
	if err != nil {
		return nil, err
	}
	if r, err := filepath.Rel(root, real); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("path %q leads outside the working directory", rel)
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	return f, nil
}

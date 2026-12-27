package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"unicode"
)

// Folder is supplied by the controller, never by a model call. Binding pins
// both the Mac grant and the selected folder across plans and daemon restarts.
type Folder struct {
	Root, Path, Binding string
}

func (f Folder) Label() string {
	if f.Path == "" {
		return f.Root
	}
	return f.Root + "/" + f.Path
}

// A partial policy change must not implicitly grant an unrelated directory
// that has replaced a previously authorized one at the same path.
func (e *Engine) SameRoot(other *Engine, id string) bool {
	return e.roots[id] != nil && other.roots[id] != nil && os.SameFile(e.roots[id], other.roots[id])
}

func (e *Engine) openRoot(id string) (*os.Root, error) {
	if e.roots[id] == nil {
		return nil, ErrDenied
	}
	root, err := os.OpenRoot(e.cfg.Roots[id])
	if err != nil {
		return nil, ErrDenied
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, e.roots[id]) {
		root.Close()
		return nil, ErrDenied
	}
	return root, nil
}

func folderPath(p string) bool {
	return len(p) <= 4096 && validPath(p) && strings.IndexFunc(p, unicode.IsControl) < 0
}

// Reject links and check the opened directory against its original entry.
func openChild(dir *os.Root, name string) (*os.Root, os.FileInfo, error) {
	entry, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || err == nil && entry.Mode().IsRegular() {
		return nil, nil, ErrPath
	}
	if err != nil || !entry.IsDir() {
		return nil, nil, ErrDenied
	}
	child, err := dir.OpenRoot(name)
	if err != nil {
		return nil, nil, ErrDenied
	}
	info, err := child.Stat(".")
	if err != nil || !os.SameFile(entry, info) {
		child.Close()
		return nil, nil, ErrDenied
	}
	return child, info, nil
}

// Do not use Folders here: it starts at the grant, not the pinned project.
// Return only a bounded, single level of names, never file contents.
func (e *Engine) listProject(ctx context.Context, s Scope, rel string) (Result, error) {
	if rel != "" && rel != "." {
		rel = strings.TrimSuffix(rel, "/")
		if !folderPath(rel) {
			return Result{}, ErrInvalid
		}
	}
	dir, err := e.OpenFolder(*s.Workdir)
	if err != nil {
		return Result{}, err
	}
	if rel != "" && rel != "." {
		for part := range strings.SplitSeq(rel, "/") {
			if strings.HasPrefix(part, ".") {
				dir.Close()
				return Result{}, ErrDenied
			}
			next, _, err := openChild(dir, part)
			dir.Close()
			if err != nil {
				return Result{}, err
			}
			dir = next
		}
	}
	defer dir.Close()
	file, err := dir.Open(".")
	if err != nil {
		return Result{}, ErrDenied
	}
	defer file.Close()
	entries, err := file.ReadDir(129)
	if err != nil && err != io.EOF {
		return Result{}, ErrDenied
	}
	names := []string{}
	truncated := len(entries) > 128
	size := 0
	for _, entry := range entries[:min(128, len(entries))] {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !folderPath(name) || !(entry.IsDir() || entry.Type().IsRegular()) {
			continue
		}
		if entry.IsDir() {
			name += "/"
		}
		size += len(name)
		if size > 2048 {
			truncated = true
			break
		}
		names = append(names, name)
	}
	data, err := json.Marshal(map[string]any{"entries": names, "truncated": truncated})
	if err != nil || int64(len(data)) > e.cfg.MaxBytes {
		return Result{}, ErrLimit
	}
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	return Result{Text: string(data), Untrusted: true}, nil
}

// findProject walks the pinned project folder and returns relative paths whose
// file or folder name contains the query (case-insensitive). It never reads
// file contents, skips hidden and linked entries, and stays inside the project.
func (e *Engine) findProject(ctx context.Context, s Scope, query string) (Result, error) {
	needle := strings.ToLower(strings.TrimSpace(query))
	dir, err := e.OpenFolder(*s.Workdir)
	if err != nil {
		return Result{}, err
	}
	defer dir.Close()
	matches := []string{}
	truncated := false
	visited := 0
	walkErr := fs.WalkDir(dir.FS(), ".", func(p string, entry fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return nil
		}
		if !folderPath(p) {
			return nil
		}
		visited++
		if visited > 20000 {
			truncated = true
			return fs.SkipAll
		}
		if strings.Contains(strings.ToLower(entry.Name()), needle) {
			name := p
			if entry.IsDir() {
				name += "/"
			}
			matches = append(matches, name)
			if len(matches) >= 200 {
				truncated = true
				return fs.SkipAll
			}
		}
		return nil
	})
	if cerr := ctx.Err(); cerr != nil {
		return Result{}, cerr
	}
	if walkErr != nil {
		return Result{}, ErrDenied
	}
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	data, err := json.Marshal(map[string]any{"matches": matches, "truncated": truncated})
	if err != nil || int64(len(data)) > e.cfg.MaxBytes {
		return Result{}, ErrLimit
	}
	return Result{Text: string(data), Untrusted: true}, nil
}

// Walk one level at a time. Reject links even to siblings inside the grant,
// and compare the opened directory with the entry seen before opening it.
func (e *Engine) openFolder(id, rel string) (*os.Root, string, error) {
	if rel != "" && !folderPath(rel) {
		return nil, "", ErrInvalid
	}
	dir, err := e.openRoot(id)
	if err != nil {
		return nil, "", err
	}
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\x00%s\x00%s", id, e.cfg.Roots[id], rel)
	record := func(info os.FileInfo) {
		stat := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(hash, "\x00%d:%d", stat.Dev, stat.Ino)
	}
	record(e.roots[id])
	if rel != "" {
		for name := range strings.SplitSeq(rel, "/") {
			next, info, err := openChild(dir, name)
			dir.Close()
			if err != nil {
				return nil, "", ErrDenied
			}
			dir = next
			record(info)
		}
	}
	return dir, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (e *Engine) OpenFolder(f Folder) (*os.Root, error) {
	dir, binding, err := e.openFolder(f.Root, f.Path)
	if err != nil {
		return nil, err
	}
	if binding != f.Binding {
		dir.Close()
		return nil, ErrChanged
	}
	return dir, nil
}

func (e *Engine) Folders(id, rel string) ([]string, string, error) {
	dir, binding, err := e.openFolder(id, rel)
	if err != nil {
		return nil, "", err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return nil, "", ErrDenied
	}
	names := []string{}
	for _, entry := range entries {
		if entry.IsDir() && folderPath(path.Join(rel, entry.Name())) {
			names = append(names, entry.Name())
		}
	}
	return names, binding, nil
}

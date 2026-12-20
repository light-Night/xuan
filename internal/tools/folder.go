package tools

import (
	"crypto/sha256"
	"fmt"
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
			entry, err := dir.Lstat(name)
			if err != nil || !entry.IsDir() {
				dir.Close()
				return nil, "", ErrDenied
			}
			next, err := dir.OpenRoot(name)
			dir.Close()
			if err != nil {
				return nil, "", ErrDenied
			}
			dir = next
			info, err := dir.Stat(".")
			if err != nil || !os.SameFile(info, entry) {
				dir.Close()
				return nil, "", ErrDenied
			}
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

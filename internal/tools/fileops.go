package tools

import (
	"context"
	"errors"
	"io/fs"
	"os"
)

// opRoot opens the root that a delete or move operates in: the pinned project
// folder in project mode, otherwise the explicitly authorized grant.
func (e *Engine) opRoot(s Scope, c Call) (*os.Root, error) {
	if s.Workdir != nil {
		if c.Root != s.Workdir.Root {
			return nil, ErrDenied
		}
		return e.OpenFolder(*s.Workdir)
	}
	return e.openRoot(c.Root)
}

// opStat resolves one regular file inside the root. Missing files are ErrPath
// and anything that is not a plain file (directory, link, device) is denied.
func (e *Engine) opStat(root *os.Root, rel string) (os.FileInfo, error) {
	if !validPath(rel) {
		return nil, ErrInvalid
	}
	info, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrPath
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrDenied
	}
	return info, nil
}

func sameFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) &&
		a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode() && a.Size() == b.Size()
}

// prepareFileOp validates a delete or move before consent and pins the source
// version so a concurrent change is never silently dropped. Moves never
// overwrite an existing destination and stay inside the same root.
func (e *Engine) prepareFileOp(s Scope, c Call) (snapshot, string, string, error) {
	if e.roots[c.Root] == nil || s.Task.Roots == nil || !e.cfg.Writable[c.Root] {
		return snapshot{}, "", "", ErrDenied
	}
	root, err := e.opRoot(s, c)
	if err != nil {
		return snapshot{}, "", "", err
	}
	info, err := e.opStat(root, c.Path)
	root.Close()
	if err != nil {
		return snapshot{}, "", "", err
	}
	target := c.Root + "/" + c.Path
	if s.Workdir != nil {
		target = s.Workdir.Label() + "/" + c.Path
	}
	if c.Kind == Delete {
		return snapshot{info: info}, target, "删除 " + target, nil
	}
	if c.Dest == "" || c.Dest == c.Path || !validPath(c.Dest) {
		return snapshot{}, "", "", ErrInvalid
	}
	root, err = e.opRoot(s, c)
	if err != nil {
		return snapshot{}, "", "", err
	}
	_, err = e.opStat(root, c.Dest)
	root.Close()
	switch {
	case err == nil:
		return snapshot{}, "", "", ErrChanged
	case !errors.Is(err, ErrPath):
		return snapshot{}, "", "", err
	}
	target += " → " + c.Dest
	return snapshot{info: info}, target, "移动到 " + target, nil
}

func (e *Engine) removeFile(ctx context.Context, s Scope, c Call, before snapshot) (Result, error) {
	root, err := e.opRoot(s, c)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	e.files.Lock()
	defer e.files.Unlock()
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	if err := e.verifyFile(root, c, before); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := root.Remove(c.Path); err != nil {
		return Result{}, ErrFailed
	}
	return Result{Text: "deleted"}, nil
}

func (e *Engine) moveFile(ctx context.Context, s Scope, c Call, before snapshot) (Result, error) {
	root, err := e.opRoot(s, c)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	e.files.Lock()
	defer e.files.Unlock()
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	if err := e.verifyFile(root, c, before); err != nil {
		return Result{}, err
	}
	if _, err := e.opStat(root, c.Dest); err == nil {
		return Result{}, ErrChanged
	} else if !errors.Is(err, ErrPath) {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := root.Rename(c.Path, c.Dest); err != nil {
		return Result{}, ErrFailed
	}
	return Result{Text: "moved"}, nil
}

func (e *Engine) verifyFile(root *os.Root, c Call, before snapshot) error {
	info, err := e.opStat(root, c.Path)
	if err != nil || !sameFile(before.info, info) {
		return ErrChanged
	}
	return nil
}

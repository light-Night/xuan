package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

func validPath(p string) bool {
	return p != "." && fs.ValidPath(p) && !strings.ContainsAny(p, "\\\r\n\x00")
}

// Pin the selected parent directory during each operation. Root enforces
// containment even if a component is swapped for a symlink during traversal.
func (e *Engine) parent(s Scope, c Call) (*os.Root, error) {
	if c.Kind == Read && s.Workdir != nil && (c.Path == "." || c.Path == "" ||
		strings.HasSuffix(c.Path, "/") && validPath(strings.TrimSuffix(c.Path, "/"))) {
		return nil, ErrPath
	}
	if !validPath(c.Path) {
		return nil, ErrInvalid
	}
	var root *os.Root
	var err error
	if s.Workdir != nil {
		if c.Root != s.Workdir.Root {
			return nil, ErrDenied
		}
		root, err = e.OpenFolder(*s.Workdir)
	} else {
		root, err = e.openRoot(c.Root)
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(path.Dir(c.Path))
	if c.Kind == Read && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
		return nil, ErrPath
	}
	if err != nil {
		return nil, ErrDenied
	}
	return dir, nil
}

type snapshot struct {
	dir, info os.FileInfo
	text      string
}

func (v snapshot) matches(other snapshot) bool {
	if !os.SameFile(v.dir, other.dir) {
		return false
	}
	if v.info == nil || other.info == nil {
		return v.info == other.info
	}
	return os.SameFile(v.info, other.info) && v.info.ModTime().Equal(other.info.ModTime()) &&
		v.info.Mode() == other.info.Mode() && v.info.Size() == other.info.Size()
}

func readBounded(r io.Reader, limit int64) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return "", ErrFailed
	}
	if int64(len(b)) > limit {
		return "", ErrLimit
	}
	text := string(b)
	if !validText(text) {
		return "", ErrInvalid
	}
	return text, nil
}

func version(dir *os.Root, c Call) (snapshot, error) {
	var v snapshot
	var err error
	v.dir, err = dir.Stat(".")
	if err != nil {
		return v, ErrFailed
	}
	name := path.Base(c.Path)
	v.info, err = dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		if c.Kind == Write {
			return v, nil
		}
		return v, ErrPath
	}
	if c.Kind == Read && err == nil && v.info.IsDir() {
		return v, ErrPath
	}
	if err != nil || !v.info.Mode().IsRegular() {
		return v, ErrDenied
	}
	return v, nil
}

func (e *Engine) inspect(dir *os.Root, c Call, allowRead bool) (snapshot, error) {
	v, err := version(dir, c)
	if err != nil || v.info == nil {
		return v, err
	}
	if !allowRead {
		return snapshot{}, ErrDenied
	}
	f, err := dir.OpenFile(path.Base(c.Path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return v, ErrDenied
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, v.info) {
		return v, ErrChanged
	}
	v.text, err = readBounded(f, e.cfg.MaxBytes)
	return v, err
}

// Show both complete versions, including trailing newline changes. A write
// grant alone permits creation but cannot disclose an existing file in a diff.
func (e *Engine) preview(s Scope, c Call) (snapshot, string, error) {
	if int64(len(c.Content)) > e.cfg.MaxBytes {
		return snapshot{}, "", ErrLimit
	}
	if !validText(c.Content) {
		return snapshot{}, "", ErrInvalid
	}
	dir, err := e.parent(s, c)
	if err != nil {
		return snapshot{}, "", err
	}
	defer dir.Close()
	v, err := e.inspect(dir, c, s.Device.Read && s.Task.Read && e.cfg.Allow.Read)
	if err != nil {
		return snapshot{}, "", err
	}
	var diff strings.Builder
	if v.info == nil {
		diff.WriteString("--- /dev/null\n")
	} else {
		diff.WriteString("--- " + c.Path + "\n")
	}
	diff.WriteString("+++ " + c.Path + "\n")
	for i, text := range []string{v.text, c.Content} {
		for line := range strings.Lines(text) {
			diff.WriteByte("-+"[i])
			diff.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				diff.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	return v, diff.String(), nil
}

func (e *Engine) previewEdit(s Scope, c Call) (snapshot, string, string, error) {
	if c.OldText == "" || c.OldText == c.NewText || !validText(c.OldText) || !validText(c.NewText) {
		return snapshot{}, "", "", ErrInvalid
	}
	dir, err := e.parent(s, c)
	if err != nil {
		return snapshot{}, "", "", err
	}
	defer dir.Close()
	v, err := e.inspect(dir, c, s.Device.Read && s.Task.Read && e.cfg.Allow.Read)
	if err != nil {
		return snapshot{}, "", "", err
	}
	if v.info == nil {
		return snapshot{}, "", "", ErrPath
	}
	if strings.Count(v.text, c.OldText) != 1 {
		return snapshot{}, "", "", ErrInvalid
	}
	updated := strings.Replace(v.text, c.OldText, c.NewText, 1)
	if int64(len(updated)) > e.cfg.MaxBytes {
		return snapshot{}, "", "", ErrLimit
	}
	var diff strings.Builder
	diff.WriteString("--- " + c.Path + "\n")
	diff.WriteString("+++ " + c.Path + "\n")
	for i, text := range []string{c.OldText, c.NewText} {
		for line := range strings.Lines(text) {
			diff.WriteByte("-+"[i])
			diff.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				diff.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	return v, diff.String(), updated, nil
}

func (e *Engine) file(ctx context.Context, s Scope, c Call, before snapshot) (Result, error) {
	dir, err := e.parent(s, c)
	if err != nil {
		return Result{}, err
	}
	defer dir.Close()
	if c.Kind == Read {
		v, err := e.inspect(dir, c, true)
		if err != nil {
			return Result{}, err
		}
		if !e.cfg.PreapproveReads && !before.matches(v) {
			return Result{}, ErrChanged
		}
		if err := s.check(ctx); err != nil {
			return Result{}, err
		}
		return Result{Text: v.text, Untrusted: true}, nil
	}

	// Prepare the replacement privately. Never truncate the original, even
	// if a concurrent edit, revocation or cancellation invalidates consent.
	tmp := ".xuan-" + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Result{}, ErrFailed
	}
	defer dir.Remove(tmp)
	_, err = f.WriteString(c.Content)
	if f.Close() != nil || err != nil {
		return Result{}, ErrFailed
	}
	e.files.Lock()
	defer e.files.Unlock()
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	current, err := e.inspect(dir, c, before.info != nil)
	if err != nil || !before.matches(current) || before.text != current.text {
		return Result{}, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	name := path.Base(c.Path)
	if before.info == nil {
		// Exclusive create: never replace a new file after preview.
		err = dir.Link(tmp, name)
	} else {
		err = dir.Rename(tmp, name)
	}
	if errors.Is(err, fs.ErrExist) {
		return Result{}, ErrChanged
	}
	if err != nil {
		return Result{}, ErrFailed
	}
	return Result{Text: "written"}, nil
}

package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestListProjectRequiresReadAndPinnedFolder(t *testing.T) {
	cfg := fileConfig(t)
	base := cfg.Roots["notes"]
	dir := filepath.Join(base, "我的知识库")
	if err := os.MkdirAll(filepath.Join(dir, "模板"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(base, "parent.md"), "outside")
	write(t, filepath.Join(dir, ".hidden"), "private")
	write(t, filepath.Join(dir, "模板", "笔记.md"), "private")
	if err := os.Symlink("..", filepath.Join(dir, "up")); err != nil {
		t.Fatal(err)
	}
	e := engine(t, cfg)
	_, binding, err := e.Folders("notes", "我的知识库")
	if err != nil {
		t.Fatal(err)
	}
	s := scope()
	s.LocalOnly = true
	s.Workdir = &Folder{Root: "notes", Path: "我的知识库", Binding: binding}
	call := Call{Kind: List, Root: "notes", Path: "."}
	for rel, expected := range map[string]string{".": "模板/", "模板/": "笔记.md"} {
		call.Path = rel
		got, err := e.Execute(t.Context(), s, call, nil)
		if err != nil || !got.Untrusted || got.Text != `{"entries":["`+expected+`"],"truncated":false}` {
			t.Fatal(got, err)
		}
	}
	for _, rel := range []string{"up", "../", "/tmp", "/", "模板/../", ".hidden", "模板/笔记.md"} {
		call.Path = rel
		if _, err := e.Execute(t.Context(), s, call, nil); err == nil {
			t.Error("allowed invalid listing", rel)
		}
	}
	for _, rel := range []string{".", "模板", "模板/", "模板/缺失.md", "未知/笔记.md"} {
		if _, err := e.Execute(t.Context(), s, Call{Kind: Read, Root: "notes", Path: rel}, nil); !errors.Is(err, ErrPath) {
			t.Errorf("expected correctable path error for %q, got %v", rel, err)
		}
	}
	call.Path = "."
	for _, restrict := range []func(*Scope){
		func(s *Scope) { s.Workdir = nil },
		func(s *Scope) { s.Task.Read = false },
		func(s *Scope) { s.Device.Read = false },
		func(s *Scope) { s.Task.Roots = nil },
		func(s *Scope) { s.Authorized = func() bool { return false } },
	} {
		limited := s
		restrict(&limited)
		if _, err := e.Execute(t.Context(), limited, call, nil); !errors.Is(err, ErrDenied) {
			t.Fatal("unscoped listing", err)
		}
	}
	cfg.PreapproveReads = false
	if _, err := engine(t, cfg).Execute(t.Context(), s, call, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("bypassed read policy", err)
	}
	for i := range 130 {
		write(t, filepath.Join(dir, fmt.Sprintf("%03d.md", i)), "")
	}
	if got, err := e.Execute(t.Context(), s, call, nil); err != nil || !strings.Contains(got.Text, `"truncated":true`) {
		t.Fatal("unbounded listing", got, err)
	}
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(t.Context(), s, call, nil); !errors.Is(err, ErrChanged) {
		t.Fatal("listed replaced folder", err)
	}
}

func TestProjectFolderConfinesToolsAndRechecksBinding(t *testing.T) {
	cfg := fileConfig(t)
	base := cfg.Roots["notes"]
	dir := filepath.Join(base, "selected")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(base, "file"), "outside")
	write(t, filepath.Join(dir, "file"), "inside")
	for name, target := range map[string]string{"alias": "selected", "selected/up": ".."} {
		if err := os.Symlink(target, filepath.Join(base, name)); err != nil {
			t.Fatal(err)
		}
	}
	e := engine(t, cfg)
	names, _, err := e.Folders("notes", "")
	if err != nil || !slices.Equal(names, []string{"selected"}) {
		t.Fatal(names, err)
	}
	for _, name := range []string{"alias", "selected/up", "..", ".", "/tmp", "selected/../selected", "file"} {
		if _, _, err := e.Folders("notes", name); err == nil {
			t.Fatal("listed invalid folder", name)
		}
	}
	_, binding, err := e.Folders("notes", "selected")
	if err != nil {
		t.Fatal(err)
	}
	s := scope()
	s.Workdir = &Folder{Root: "notes", Path: "selected", Binding: binding}
	read := Call{Kind: Read, Root: "notes", Path: "file"}
	got, err := e.Execute(t.Context(), s, read, nil)
	if err != nil || got.Text != "inside" {
		t.Fatal(got, err)
	}
	for _, path := range []string{"../file", "up/file", "/file"} {
		for _, kind := range []string{Read, Write} {
			call := Call{Kind: kind, Root: "notes", Path: path}
			if _, err := e.Execute(t.Context(), s, call, func(Approval) {
				t.Fatal("asked to approve invalid path")
			}); err == nil {
				t.Fatal("allowed outside access", call)
			}
		}
	}
	change := Call{Kind: Write, Root: "notes", Path: "file", Content: "changed"}
	_, err = e.Execute(t.Context(), s, change, func(a Approval) {
		if a.Target != "notes/selected/file" {
			t.Fatal(a.Target)
		}
		if err := os.Rename(dir, dir+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		approve(t, e)(a)
	})
	if err == nil {
		t.Fatal("write allowed after folder replacement")
	}
	if _, err := e.OpenFolder(*s.Workdir); err == nil {
		t.Fatal("reused replaced directory binding")
	}
}

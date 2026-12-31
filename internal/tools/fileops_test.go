package tools

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteProjectRemovesFileAfterApproval(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "旧笔记.md")
	write(t, target, "content\n")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	call := Call{Kind: Delete, Root: "notes", Path: "旧笔记.md"}

	var detail string
	got, err := e.Execute(t.Context(), s, call, func(a Approval) {
		detail = a.Detail
		if a.Target != "notes/知识库/旧笔记.md" {
			t.Errorf("target = %q", a.Target)
		}
		if err := e.Decide("phone", "task", a.ID, true); err != nil {
			t.Errorf("decide: %v", err)
		}
	})
	if err != nil || got.Text != "deleted" {
		t.Fatalf("delete failed: res=%+v err=%v", got, err)
	}
	if detail == "" {
		t.Fatal("missing approval detail")
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file still exists: %v", err)
	}

	// A missing file is ErrPath; a directory is denied.
	if _, err := e.Execute(t.Context(), s, call, approve(t, e)); !errors.Is(err, ErrPath) {
		t.Fatalf("missing delete err = %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(t.Context(), s, Call{Kind: Delete, Root: "notes", Path: "sub"}, approve(t, e)); !errors.Is(err, ErrDenied) {
		t.Fatalf("directory delete err = %v", err)
	}
}

func TestDeleteProjectDetectsConcurrentChange(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "草稿.md")
	write(t, target, "one\n")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	_, err := e.Execute(t.Context(), s, Call{Kind: Delete, Root: "notes", Path: "草稿.md"}, func(a Approval) {
		write(t, target, "changed content\n")
		if err := e.Decide("phone", "task", a.ID, true); err != nil {
			t.Errorf("decide: %v", err)
		}
	})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if _, err := os.Lstat(target); err != nil {
		t.Fatalf("file was removed despite change: %v", err)
	}
}

func TestMoveProjectRenamesInsideFolder(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "草稿.md"), "hello\n")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")

	got, err := e.Execute(t.Context(), s, Call{Kind: Move, Root: "notes", Path: "草稿.md", Dest: "定稿.md"}, approve(t, e))
	if err != nil || got.Text != "moved" {
		t.Fatalf("move failed: res=%+v err=%v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "定稿.md")); err != nil {
		t.Fatalf("destination missing: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "草稿.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still present: %v", err)
	}

	// Never overwrite an existing destination.
	write(t, filepath.Join(dir, "其它.md"), "x\n")
	if _, err := e.Execute(t.Context(), s, Call{Kind: Move, Root: "notes", Path: "定稿.md", Dest: "其它.md"}, approve(t, e)); !errors.Is(err, ErrChanged) {
		t.Fatalf("overwrite err = %v", err)
	}

	// Escaping the project and self-moves are rejected before consent.
	for _, dest := range []string{"../x.md", "定稿.md", ""} {
		if _, err := e.Execute(t.Context(), s, Call{Kind: Move, Root: "notes", Path: "定稿.md", Dest: dest}, approve(t, e)); !errors.Is(err, ErrInvalid) {
			t.Errorf("dest %q err = %v", dest, err)
		}
	}
}

func TestFileOpsRejectUnwritableRoot(t *testing.T) {
	cfg := fileConfig(t)
	cfg.Writable = map[string]bool{}
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "a.md"), "x\n")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	for _, call := range []Call{
		{Kind: Delete, Root: "notes", Path: "a.md"},
		{Kind: Move, Root: "notes", Path: "a.md", Dest: "b.md"},
	} {
		if _, err := e.Execute(t.Context(), s, call, approve(t, e)); !errors.Is(err, ErrDenied) {
			t.Errorf("%s on unwritable root err = %v", call.Kind, err)
		}
	}
}

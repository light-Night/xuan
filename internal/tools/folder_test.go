package tools

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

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

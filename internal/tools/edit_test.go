package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditPartialFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.md")
	if err := os.WriteFile(path, []byte("line1\nold value\nline3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allow := Permissions{Read: true, Write: true, Roots: []string{"notes"}}
	eng, err := New(Config{
		Allow:           allow,
		Roots:           map[string]string{"notes": dir},
		Writable:        map[string]bool{"notes": true},
		PreapproveReads: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{
		DeviceID: "dev1", TaskID: "task1", LocalOnly: true,
		Device: allow, Task: allow, Authorized: func() bool { return true },
	}

	var diff string
	res, err := eng.Execute(t.Context(), scope, Call{
		Kind: Edit, Root: "notes", Path: "note.md", OldText: "old value", NewText: "new value",
	}, func(a Approval) {
		diff = a.Diff
		if err := eng.Decide("dev1", "task1", a.ID, true); err != nil {
			t.Errorf("decide: %v", err)
		}
	})
	if err != nil || res.Text != "written" {
		t.Fatalf("edit failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(diff, "-old value") || !strings.Contains(diff, "+new value") {
		t.Fatalf("unexpected diff:\n%s", diff)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "line1\nnew value\nline3\n" {
		t.Fatalf("file content = %q, err = %v", string(got), err)
	}

	// Missing snippet fails with ErrInvalid.
	if _, err := eng.Execute(t.Context(), scope, Call{
		Kind: Edit, Root: "notes", Path: "note.md", OldText: "not here", NewText: "x",
	}, nil); err != ErrInvalid {
		t.Fatalf("missing snippet err = %v, want ErrInvalid", err)
	}

	// Ambiguous snippet fails with ErrInvalid.
	if err := os.WriteFile(path, []byte("dup\ndup\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Execute(t.Context(), scope, Call{
		Kind: Edit, Root: "notes", Path: "note.md", OldText: "dup", NewText: "one",
	}, nil); err != ErrInvalid {
		t.Fatalf("ambiguous snippet err = %v, want ErrInvalid", err)
	}

	// Missing file fails with ErrPath.
	if _, err := eng.Execute(t.Context(), scope, Call{
		Kind: Edit, Root: "notes", Path: "missing.md", OldText: "a", NewText: "b",
	}, nil); err != ErrPath {
		t.Fatalf("missing file err = %v, want ErrPath", err)
	}
}

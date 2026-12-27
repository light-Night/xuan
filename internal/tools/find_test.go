package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func bindProject(t *testing.T, e *Engine, root, path string) Scope {
	t.Helper()
	_, binding, err := e.Folders(root, path)
	if err != nil {
		t.Fatal(err)
	}
	s := scope()
	s.LocalOnly = true
	s.Workdir = &Folder{Root: root, Path: path, Binding: binding}
	return s
}

func findMatches(t *testing.T, e *Engine, s Scope, call Call) ([]string, bool) {
	t.Helper()
	got, err := e.Execute(t.Context(), s, call, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Untrusted {
		t.Fatal("find results must stay untrusted")
	}
	var out struct {
		Matches   []string `json:"matches"`
		Truncated bool     `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(got.Text), &out); err != nil {
		t.Fatal(err)
	}
	return out.Matches, out.Truncated
}

func TestFindProjectSearchesNamesInsidePinnedFolder(t *testing.T) {
	cfg := fileConfig(t)
	base := cfg.Roots["notes"]
	dir := filepath.Join(base, "知识库")
	if err := os.MkdirAll(filepath.Join(dir, "笔记模板"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "会议笔记.md"), "")
	write(t, filepath.Join(dir, "笔记模板", "日报.md"), "")
	write(t, filepath.Join(dir, "无关.txt"), "")
	write(t, filepath.Join(dir, ".hidden-笔记.md"), "")
	write(t, filepath.Join(dir, ".git", "笔记"), "")
	if err := os.Symlink("..", filepath.Join(dir, "escape-笔记")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(base, "父级笔记.md"), "outside")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	call := Call{Kind: Find, Root: "notes", Query: "笔记"}
	matches, truncated := findMatches(t, e, s, call)

	slices.Sort(matches)
	want := []string{"会议笔记.md", "笔记模板/"}
	if !slices.Equal(matches, want) || truncated {
		t.Fatalf("matches = %v (truncated=%v)", matches, truncated)
	}

	// A folder-name query returns the folder but not the files inside it.
	matches, _ = findMatches(t, e, s, Call{Kind: Find, Root: "notes", Query: "模板"})
	if !slices.Equal(matches, []string{"笔记模板/"}) {
		t.Fatalf("folder query = %v", matches)
	}
}

func TestFindProjectRejectsUnscopedOrInvalidCalls(t *testing.T) {
	cfg := fileConfig(t)
	base := cfg.Roots["notes"]
	dir := filepath.Join(base, "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "笔记.md"), "")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	call := Call{Kind: Find, Root: "notes", Query: "笔记"}

	for _, query := range []string{"", "   ", string(make([]byte, 300))} {
		if _, err := e.Execute(t.Context(), s, Call{Kind: Find, Root: "notes", Query: query}, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid query %q: %v", query, err)
		}
	}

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
			t.Errorf("unscoped find allowed: %v", err)
		}
	}

	// Searching a folder other than the pinned one is refused.
	if _, err := e.Execute(t.Context(), s, Call{Kind: Find, Root: "other", Query: "笔记"}, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("search across roots was allowed")
	}

	// A manual read policy disables the pre-approved search.
	cfg.PreapproveReads = false
	if _, err := engine(t, cfg).Execute(t.Context(), s, call, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("bypassed read policy")
	}
}

func TestFindProjectBoundsResultsAndDetectsReplacedFolder(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 205 {
		write(t, filepath.Join(dir, fmt.Sprintf("笔记%03d.md", i)), "")
	}
	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	_, truncated := findMatches(t, e, s, Call{Kind: Find, Root: "notes", Query: "笔记"})
	if !truncated {
		t.Fatal("unbounded find results")
	}

	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(t.Context(), s, Call{Kind: Find, Root: "notes", Query: "笔记"}, nil); !errors.Is(err, ErrChanged) {
		t.Fatalf("searched a replaced folder: %v", err)
	}
}

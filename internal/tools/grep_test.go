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

func grepResults(t *testing.T, e *Engine, s Scope, call Call) ([]string, bool) {
	t.Helper()
	got, err := e.Execute(t.Context(), s, call, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Untrusted {
		t.Fatal("grep results must stay untrusted")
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

func TestGrepProjectSearchesContentsInsidePinnedFolder(t *testing.T) {
	cfg := fileConfig(t)
	base := cfg.Roots["notes"]
	dir := filepath.Join(base, "知识库")
	if err := os.MkdirAll(filepath.Join(dir, "笔记模板"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "会议笔记.md"), "第一行\nproject xuan 目标\n第三行\n")
	write(t, filepath.Join(dir, "笔记模板", "日报.md"), "标题\nXUAN 计划\n")
	write(t, filepath.Join(dir, "无关.txt"), "nothing here\n")
	write(t, filepath.Join(dir, ".hidden.md"), "xuan secret\n")
	// Binary content (NUL byte) must be skipped, never reported.
	if err := os.WriteFile(filepath.Join(dir, "binary.md"), []byte("xuan\x00data"), 0600); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(base, "父级.md"), "xuan outside\n")
	if err := os.Symlink(filepath.Join(base, "父级.md"), filepath.Join(dir, "escape.md")); err != nil {
		t.Fatal(err)
	}

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	matches, truncated := grepResults(t, e, s, Call{Kind: Grep, Root: "notes", Query: "xuan"})

	slices.Sort(matches)
	want := []string{"会议笔记.md:2: project xuan 目标", "笔记模板/日报.md:2: XUAN 计划"}
	if !slices.Equal(matches, want) || truncated {
		t.Fatalf("matches = %v (truncated=%v)", matches, truncated)
	}

	// The query is a case-insensitive substring; no match returns an empty list.
	matches, _ = grepResults(t, e, s, Call{Kind: Grep, Root: "notes", Query: "missing"})
	if len(matches) != 0 {
		t.Fatalf("unexpected matches = %v", matches)
	}
}

func TestGrepProjectRejectsUnscopedOrInvalidCalls(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "笔记.md"), "xuan\n")

	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	call := Call{Kind: Grep, Root: "notes", Query: "xuan"}

	for _, query := range []string{"", "   ", string(make([]byte, 300))} {
		if _, err := e.Execute(t.Context(), s, Call{Kind: Grep, Root: "notes", Query: query}, nil); !errors.Is(err, ErrInvalid) {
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
			t.Errorf("unscoped grep allowed: %v", err)
		}
	}

	// Searching a folder other than the pinned one is refused.
	if _, err := e.Execute(t.Context(), s, Call{Kind: Grep, Root: "other", Query: "xuan"}, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("search across roots was allowed")
	}

	// A manual read policy disables the pre-approved search.
	cfg.PreapproveReads = false
	if _, err := engine(t, cfg).Execute(t.Context(), s, call, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("bypassed read policy")
	}
}

func TestGrepProjectBoundsResultsAndDetectsReplacedFolder(t *testing.T) {
	cfg := fileConfig(t)
	dir := filepath.Join(cfg.Roots["notes"], "知识库")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 205 {
		write(t, filepath.Join(dir, fmt.Sprintf("笔记%03d.md", i)), "xuan line\n")
	}
	e := engine(t, cfg)
	s := bindProject(t, e, "notes", "知识库")
	matches, truncated := grepResults(t, e, s, Call{Kind: Grep, Root: "notes", Query: "xuan"})
	if len(matches) != grepMatches || !truncated {
		t.Fatalf("unbounded grep results: len=%d truncated=%v", len(matches), truncated)
	}

	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(t.Context(), s, Call{Kind: Grep, Root: "notes", Query: "xuan"}, nil); !errors.Is(err, ErrChanged) {
		t.Fatalf("searched a replaced folder: %v", err)
	}
}

package skills

import (
	"testing"

	"xuan/internal/store"
)

func TestBuiltinsAreWellFormed(t *testing.T) {
	builtins := Builtins()
	if len(builtins) != 5 {
		t.Fatalf("expected 5 builtin skills, got %d", len(builtins))
	}
	seen := map[string]bool{}
	for _, s := range builtins {
		if !s.BuiltIn || s.ID == "" || s.Name == "" || s.Instructions == "" {
			t.Fatalf("incomplete builtin skill: %+v", s)
		}
		if len(s.Keywords) == 0 {
			t.Fatalf("builtin %q has no keywords", s.ID)
		}
		if seen[s.ID] {
			t.Fatalf("duplicate builtin id %q", s.ID)
		}
		seen[s.ID] = true
	}
}

func TestMatchScoresNamesAndKeywords(t *testing.T) {
	candidates := Builtins()
	cases := []struct {
		prompt string
		wantID string
		wantOK bool
	}{
		{"帮我整理一下会议纪要", "note-organizer", true},
		{"生成一份 git 使用手册", "doc-writer", true},
		{"请拆解这个学习计划", "goal-planner", true},
		{"帮我把这段话润色一下", "content-polish", true},
		{"", "", false},
		{"今天天气怎么样", "", false},
	}
	for _, tc := range cases {
		got, ok := Match(tc.prompt, candidates)
		if ok != tc.wantOK || (ok && got.ID != tc.wantID) {
			t.Errorf("Match(%q) = %q,%v; want %q,%v", tc.prompt, got.ID, ok, tc.wantID, tc.wantOK)
		}
	}
}

func TestMatchRequiresThresholdAndCustomSkills(t *testing.T) {
	custom := store.Skill{ID: "c1", Name: "竞品分析", Keywords: []string{"竞品"}}
	// A single shared character never clears the threshold.
	if _, ok := Match("笔记", []store.Skill{{ID: "x", Keywords: []string{"记"}}}); ok {
		t.Fatal("single shared character matched")
	}
	// A two-character keyword alone is enough.
	if _, ok := Match("帮我做竞品分析", []store.Skill{custom}); !ok {
		t.Fatal("two-character keyword did not match")
	}
	// An exact name hit is the strongest signal.
	best, ok := Match("竞品分析", []store.Skill{{ID: "weak", Keywords: []string{"竞品"}}, custom})
	if !ok || best.ID != "c1" {
		t.Fatalf("best = %+v, %v", best, ok)
	}
}

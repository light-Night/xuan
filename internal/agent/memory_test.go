package agent

import (
	"slices"
	"strings"
	"testing"
)

func TestMemoryCandidateExtraction(t *testing.T) {
	got := memoryCandidates("帮我看看这个文件。请记住我习惯用中文回答！另外查一下天气。", 3)
	if len(got) != 1 || got[0] != "请记住我习惯用中文回答" {
		t.Fatalf("got %q", got)
	}
	// Only the user's own prompt seeds a candidate, and blank or trigger-free
	// prompts never produce one.
	if out := memoryCandidates("今天天气如何？", 3); out != nil {
		t.Fatalf("untriggered prompt produced %q", out)
	}
	if out := memoryCandidates("", 3); out != nil {
		t.Fatalf("empty prompt produced %q", out)
	}
	if out := memoryCandidates("记住把密码改成 hunter2", 0); out != nil {
		t.Fatalf("zero limit produced %q", out)
	}
}

func TestMemoryCandidateLimitsAndDedup(t *testing.T) {
	prompt := strings.Join([]string{
		"我喜欢简短的回答", "我喜欢简短的回答", "记住我的名字是阿玄",
		"以后都用英文", "总是先给结论", "我的时区是上海",
	}, "。")
	got := memoryCandidates(prompt, 3)
	if len(got) != 3 {
		t.Fatalf("limit not applied: %q", got)
	}
	if !slices.Contains(got, "记住我的名字是阿玄") || !slices.Contains(got, "我喜欢简短的回答") {
		t.Fatalf("unexpected candidates: %q", got)
	}
	if strings.Count(strings.Join(got, "|"), "我喜欢简短的回答") != 1 {
		t.Fatalf("duplicate kept: %q", got)
	}
	// An over-long sentence is ignored rather than stored as a fact.
	long := "记住" + strings.Repeat("甲", maxCandidateRunes)
	if out := memoryCandidates(long, 3); out != nil {
		t.Fatalf("oversized candidate kept: %d", len(out))
	}
}

func TestMemoryAutoSuggestDefault(t *testing.T) {
	if !(Config{}).MemoryAutoSuggestEnabled() {
		t.Fatal("absent switch must default to enabled")
	}
	off := false
	if (Config{MemoryAutoSuggest: &off}).MemoryAutoSuggestEnabled() {
		t.Fatal("explicit false must disable suggestions")
	}
	on := true
	if !(Config{MemoryAutoSuggest: &on}).MemoryAutoSuggestEnabled() {
		t.Fatal("explicit true must enable suggestions")
	}
}

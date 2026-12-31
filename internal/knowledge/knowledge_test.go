package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func search(t *testing.T, s *Store, q string, grants map[string]string) []Citation {
	t.Helper()
	results, err := s.Search(t.Context(), q, grants, 10)
	if err != nil {
		t.Fatal(err)
	}
	return results
}

func TestMemories(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	for _, bad := range []string{" \n", "foo\x00bar", "\xff", strings.Repeat("x", 16385)} {
		if _, err := s.CreateMemory(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid memory: %v", err)
		}
	}
	m, err := s.CreateMemory(ctx, "  用中文回答  ")
	if err != nil || m.ID == "" || m.Text != "用中文回答" || m.CreatedAt.IsZero() {
		t.Fatalf("create: %+v %v", m, err)
	}
	if _, err := s.UpdateMemory(ctx, m.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	edited, err := s.UpdateMemory(ctx, m.ID, "English")
	if err != nil || edited.ID != m.ID || edited.Text != "English" || !edited.CreatedAt.Equal(m.CreatedAt) || edited.UpdatedAt.Before(m.UpdatedAt) {
		t.Fatalf("update: %+v %v", edited, err)
	}
	again, err := New(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.ListMemories(ctx); err != nil || len(got) != 1 || got[0] != edited {
		t.Fatalf("list: %+v %v", got, err)
	}
	if err := again.DeleteMemory(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMemory(ctx, m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	if _, err := s.UpdateMemory(ctx, m.ID, "changed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	if got, err := s.ListMemories(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty: %+v %v", got, err)
	}
}

func TestMemoryCandidates(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	if n, err := s.SuggestMemories(ctx, "task-1", []string{"", "  ", "\x00"}); err != nil || n != 0 {
		t.Fatalf("blank suggestion: %d %v", n, err)
	}
	if n, err := s.SuggestMemories(ctx, "task-1", []string{"记住我喜欢半糖", "记住我喜欢半糖", ""}); err != nil || n != 1 {
		t.Fatalf("suggest: %d %v", n, err)
	}
	pending, err := s.ListCandidates(ctx)
	if err != nil || len(pending) != 1 || pending[0].TaskID != "task-1" || pending[0].Text != "记住我喜欢半糖" {
		t.Fatalf("list: %+v %v", pending, err)
	}
	// A second task must not duplicate an existing pending candidate.
	if n, err := s.SuggestMemories(ctx, "task-2", []string{"记住我喜欢半糖"}); err != nil || n != 0 {
		t.Fatalf("duplicate suggestion: %d %v", n, err)
	}
	if err := s.DismissCandidate(ctx, pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DismissCandidate(ctx, pending[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("dismiss twice: %v", err)
	}
	if got, err := s.ListCandidates(ctx); err != nil || len(got) != 0 {
		t.Fatalf("dismissed candidate still pending: %+v %v", got, err)
	}
	if _, err := s.ConfirmCandidate(ctx, pending[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirmed a dismissed candidate: %v", err)
	}

	// Confirming is the only path into knowledge_memories.
	var id string
	if _, err := s.SuggestMemories(ctx, "task-3", []string{"以后都用中文回答"}); err != nil {
		t.Fatal(err)
	}
	if pending, err = s.ListCandidates(ctx); err != nil || len(pending) != 1 {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	id = pending[0].ID
	m, err := s.ConfirmCandidate(ctx, id)
	if err != nil || m.Text != "以后都用中文回答" {
		t.Fatalf("confirm: %+v %v", m, err)
	}
	if _, err := s.ConfirmCandidate(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirm twice: %v", err)
	}
	if memories, err := s.ListMemories(ctx); err != nil || len(memories) != 1 || memories[0] != m {
		t.Fatalf("memory not created: %+v %v", memories, err)
	}
	if got, err := s.ListCandidates(ctx); err != nil || len(got) != 0 {
		t.Fatalf("confirmed candidate still pending: %+v %v", got, err)
	}
	// A confirmed memory also suppresses an identical suggestion.
	if n, err := s.SuggestMemories(ctx, "task-4", []string{"以后都用中文回答"}); err != nil || n != 0 {
		t.Fatalf("duplicate of confirmed memory: %d %v", n, err)
	}
}

func TestChineseFTSCitations(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	grants := map[string]string{"notes": dir}
	write(t, dir, "旅行/手册.MD", "\ufeff# 行程\r\n \t\r\n\r\n我喜欢杭州西湖\r\n参观 Café\r\n\r\n喜欢西边的湖")
	write(t, dir, "long.markdown", strings.Repeat("甲", chunkRunes-2)+"知识检索"+strings.Repeat("乙", chunkRunes))
	write(t, dir, "raw.txt", "游记")
	write(t, dir, "skip.html", "西湖")
	write(t, dir, "binary.md", "西湖\x00")
	write(t, dir, "invalid.md", "西湖\xff")
	write(t, dir, "huge.txt", "西湖"+strings.Repeat("x", maxFileBytes))
	if n, err := s.Index(t.Context(), "notes", dir); err != nil || n != 3 {
		t.Fatalf("index: %d, %v", n, err)
	}
	want := Citation{"notes", "旅行/手册.MD", 2, "我喜欢杭州西湖\n参观 Café"}
	for _, q := range []string{"西湖", "州西", "西湖 CAFE", "参", `"西湖"`} {
		if got := search(t, s, q, grants); len(got) != 1 || got[0] != want {
			t.Errorf("%q: got %+v", q, got)
		}
	}
	if got := search(t, s, "知识检索", grants); len(got) != 1 || got[0].Paragraph != 1 || !strings.Contains(got[0].Text, "知识检索") {
		t.Errorf("chunk boundary: %+v", got)
	}
	if got := search(t, s, `西湖 OR 游记`, grants); len(got) != 0 {
		t.Errorf("FTS operator evaluated: %+v", got)
	}
	for _, q := range []string{"", `"*`, "\x00", strings.Repeat("字", queryRunes+1)} {
		if _, err := s.Search(t.Context(), q, grants, 10); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid query: %v", err)
		}
	}
}

func TestSearchPrompt(t *testing.T) {
	s, dir, other := newStore(t), t.TempDir(), t.TempDir()
	ctx := t.Context()
	grants := map[string]string{"travel": dir}
	write(t, dir, "a.txt", "西湖边看日落。\n\nThe ferry is new.")
	write(t, dir, "boats.md", "# 杭州\n\n西湖的游船每天早上八点营业。")
	write(t, dir, "island.md", "The island ferry leaves at noon.")
	write(t, other, "excluded.md", "西湖游船几点开始营业？ When does the island ferry leave?")
	for id, path := range map[string]string{"travel": dir, "other": other} {
		if _, err := s.Index(ctx, id, path); err != nil {
			t.Fatal(err)
		}
	}
	var preamble strings.Builder
	for i := range 200 {
		fmt.Fprintf(&preamble, "example%d ", i)
	}
	for question, want := range map[string]string{
		"请问西湖游船几点开始营业？":                             "boats.md",
		"When does the island ferry leave?":         "island.md",
		preamble.String() + "请根据这些资料回答，西湖游船什么时候开放？": "boats.md",
	} {
		got, err := s.SearchPrompt(ctx, question, grants, 1)
		if err != nil || len(got) != 1 || got[0].Root != "travel" || got[0].Path != want {
			t.Errorf("want best match %s, got %+v %v", want, got, err)
		}
	}
	if got, err := s.SearchPrompt(ctx, `... " OR *`, grants, 8); err != nil || len(got) != 0 {
		t.Fatalf("empty prompt terms: %+v %v", got, err)
	}
	if got, err := s.SearchPrompt(ctx, "西湖游船几点开？", nil, 8); err != nil || len(got) != 0 {
		t.Fatalf("missing grant: %+v %v", got, err)
	}
	if err := s.Revoke(ctx, "travel"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SearchPrompt(ctx, "西湖游船几点开？", grants, 8); err != nil || len(got) != 0 {
		t.Fatalf("revoked grant: %+v %v", got, err)
	}
}

func TestGrantsAndCleanup(t *testing.T) {
	s, a, b := newStore(t), t.TempDir(), t.TempDir()
	ctx := t.Context()
	both := map[string]string{"a": a, "b": b}
	for id, path := range both {
		write(t, path, "private.txt", "私人笔记 "+id)
		if _, err := s.Index(ctx, id, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, grants := range []map[string]string{nil, {}, {"a": b}, {"unknown": a}, {"a": "."}} {
		if got := search(t, s, "私人", grants); len(got) != 0 {
			t.Errorf("unauthorized citation: %+v", got)
		}
	}
	if got, err := s.Search(ctx, "私人", map[string]string{"b": b}, 1); err != nil || len(got) != 1 || got[0].Root != "b" {
		t.Fatalf("filter before limit: %+v %v", got, err)
	}
	if _, err := s.CreateMemory(ctx, "私人"); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if got := search(t, s, "私人", both); len(got) != 1 || got[0].Root != "b" {
		t.Fatalf("after revoke: %+v", got)
	}
	if err := os.RemoveAll(b); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM knowledge_fts").Scan(&n); err != nil || n != 0 {
		t.Fatalf("index data remains: %d, %v", n, err)
	}
	if got, err := s.ListMemories(ctx); err != nil || len(got) != 1 {
		t.Fatalf("memory should survive revocation: %+v %v", got, err)
	}
	if _, err := s.Index(ctx, "a", a); err != nil {
		t.Fatal(err)
	}
	if got := search(t, s, "私人", both); len(got) != 1 || got[0].Root != "a" {
		t.Fatalf("regrant: %+v", got)
	}
}

func TestStaleAndEscapedSources(t *testing.T) {
	s, dir, outside := newStore(t), t.TempDir(), t.TempDir()
	ctx := t.Context()
	grants := map[string]string{"a": dir}
	write(t, dir, "inside.md", "inside")
	write(t, outside, "private.txt", "secret")
	for _, name := range []string{"", "private.txt"} {
		if err := os.Symlink(filepath.Join(outside, name), filepath.Join(dir, "link"+name)); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Index(ctx, "a", dir); err != nil || n != 1 {
		t.Fatalf("symlink indexed: %d %v", n, err)
	}
	if got := search(t, s, "secret", grants); len(got) != 0 {
		t.Fatal(got)
	}
	write(t, dir, "inside.md", "edited")
	if got := search(t, s, "inside", grants); len(got) != 0 {
		t.Fatalf("stale content: %+v", got)
	}
	if n, err := s.Index(ctx, "a", dir); err != nil || n != 1 {
		t.Fatalf("reindex: %d %v", n, err)
	}
	if got := search(t, s, "edited", grants); len(got) != 1 {
		t.Fatal(got)
	}
	if err := os.Remove(filepath.Join(dir, "inside.md")); err != nil {
		t.Fatal(err)
	}
	if got := search(t, s, "edited", grants); len(got) != 0 {
		t.Fatalf("deleted file: %+v", got)
	}
	if err := os.Symlink(filepath.Join(outside, "private.txt"), filepath.Join(dir, "inside.md")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Index(ctx, "a", dir); err != nil || n != 0 {
		t.Fatalf("symlink replacement: %d %v", n, err)
	}
	if _, err := s.Index(ctx, "a", filepath.Join(dir, "link")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("symlink root: %v", err)
	}
}

func TestRevokeInterruptsIndex(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	write(t, dir, "note.txt", "draft")
	if _, err := s.Index(ctx, "a", dir); err != nil {
		t.Fatal(err)
	}
	// Hold the only connection until Index is waiting to begin its transaction.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waits := s.db.Stats().WaitCount
	waitFor := func(n int64) {
		t.Helper()
		for s.db.Stats().WaitCount < waits+n {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			runtime.Gosched()
		}
	}
	indexed, revoked := make(chan error, 1), make(chan error, 1)
	go func() { _, err := s.Index(ctx, "a", dir); indexed <- err }()
	waitFor(1)
	go func() { revoked <- s.Revoke(ctx, "a") }()
	waitFor(2)
	conn.Close()
	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	if err := <-indexed; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interrupted index: %v", err)
	}
	reopened, err := New(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if got := search(t, reopened, "draft", map[string]string{"a": dir}); len(got) != 0 {
		t.Fatalf("index revived after revoke: %+v", got)
	}
}

func TestFailedCleanupDeniesAccessUntilRetry(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	write(t, dir, "note.txt", "confidential")
	if _, err := s.Index(t.Context(), "a", dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Revoke(ctx, "a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cleanup failure not reported: %v", err)
	}
	if got := search(t, s, "confidential", map[string]string{"a": dir}); len(got) != 0 {
		t.Fatalf("failed cleanup exposed results: %+v", got)
	}
	if err := s.Revoke(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
}

func TestStaleMatchesDoNotHideLaterPages(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	write(t, dir, "a.txt", strings.Repeat("match\n\n", 80))
	write(t, dir, "b.txt", "another match")
	if _, err := s.Index(t.Context(), "a", dir); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "changed")
	got, err := s.Search(t.Context(), "match", map[string]string{"a": dir}, 1)
	if err != nil || len(got) != 1 || got[0].Path != "b.txt" {
		t.Fatalf("expected valid result after stale matches: %+v %v", got, err)
	}
}

func TestRelevantMemories(t *testing.T) {
	s := newStore(t)
	for _, text := range []string{
		"用户偏好使用 Go 语言编写后端服务",
		"早餐喜欢喝美式咖啡",
		"项目部署在 macOS Apple Silicon 上",
		"每周五下午开周会",
		"笔记保存在 Obsidian 目录",
		"喜欢简洁的中文回复",
		"周末去西湖散步",
		"默认使用深色主题",
		"数据库连接使用 SQLite FTS5",
	} {
		if _, err := s.CreateMemory(t.Context(), text); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RelevantMemories(t.Context(), "帮我优化 Go 和 SQLite 性能", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d memories, want 2: %+v", len(got), got)
	}
	all, err := s.RelevantMemories(t.Context(), "无关问题", 10)
	if err != nil || len(all) != 9 {
		t.Fatalf("small set should return all 9, got %d err=%v", len(all), err)
	}
}

func TestNestedMarkdownAndFuzzySearch(t *testing.T) {
	s := newStore(t)
	dir := t.TempDir()
	nested := filepath.Join(dir, "a", "b", "c", "d")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "ignored.md"), []byte("深层秘密"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "guide.md"), []byte("西湖的游船每天早上八点开船。"), 0600); err != nil {
		t.Fatal(err)
	}
	n, err := s.Index(t.Context(), "docs", dir)
	if err != nil || n != 1 {
		t.Fatalf("Index = %d, %v; want 1, nil", n, err)
	}
	// Natural-language query that is not a contiguous literal phrase still matches via fallback.
	got, err := s.SearchPrompt(t.Context(), "西湖游船几点开", map[string]string{"docs": dir}, 5)
	if err != nil || len(got) != 1 || got[0].Path != "a/b/c/d/guide.md" {
		t.Fatalf("Search = %+v, %v", got, err)
	}
}

func TestFileAndFolderNamesAreSearchable(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	grants := map[string]string{"notes": dir}
	write(t, dir, "03_Resources/技术/git/git常用命令.md", "# 提交与回退\n\n撤销最近一次提交")
	write(t, dir, "03_Resources/技术/Docker/部署.md", "# 容器")
	if _, err := s.Index(t.Context(), "notes", dir); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"git": "03_Resources/技术/git/git常用命令.md", "常用命令": "03_Resources/技术/git/git常用命令.md",
		"docker": "03_Resources/技术/Docker/部署.md",
	} {
		if got := search(t, s, q, grants); len(got) != 1 || got[0].Path != want || got[0].Paragraph != 1 {
			t.Errorf("%q: %+v", q, got)
		}
	}
	if got := search(t, s, "技术", grants); len(got) != 2 {
		t.Errorf("folder: %+v", got)
	}
	if got := search(t, s, "md", grants); len(got) != 0 {
		t.Errorf("extension matched: %+v", got)
	}
}

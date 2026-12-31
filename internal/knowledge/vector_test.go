package knowledge

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keywordEmbedder is a deterministic local stand-in for a real embedding
// model. Each axis fires when the text contains any synonym in its group, so a
// test can control cosine ordering without a model server.
type keywordEmbedder struct {
	key      string
	groups   [][]string
	fail     bool
	embedded int
}

func (e *keywordEmbedder) Model() string { return e.key }

func (e *keywordEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if e.fail {
		return nil, errors.New("embedding model unavailable")
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		lower := strings.ToLower(text)
		vec := make([]float32, len(e.groups))
		for axis, group := range e.groups {
			for _, word := range group {
				if strings.Contains(lower, word) {
					vec[axis] = 1
					break
				}
			}
		}
		out[i] = vec
		e.embedded++
	}
	return out, nil
}

func countEmbeddings(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM knowledge_embeddings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestVectorCodecAndCosine(t *testing.T) {
	vec := []float32{0.5, -1, 2.25}
	if got := decodeVec(encodeVec(vec)); len(got) != 3 || got[0] != 0.5 || got[1] != -1 || got[2] != 2.25 {
		t.Fatalf("codec roundtrip = %v", got)
	}
	if decodeVec([]byte{1, 2, 3}) != nil {
		t.Fatal("unaligned blob accepted")
	}
	if c := cosine([]float32{1, 0}, []float32{2, 0}); math.Abs(c-1) > 1e-9 {
		t.Fatalf("parallel = %v", c)
	}
	if c := cosine([]float32{1, 0}, []float32{0, 1}); c != 0 {
		t.Fatalf("orthogonal = %v", c)
	}
	if cosine([]float32{1}, []float32{1, 0}) != 0 {
		t.Fatal("dimension mismatch should score zero")
	}
	if cosine([]float32{0, 0}, []float32{1, 0}) != 0 {
		t.Fatal("zero vector should score zero")
	}
}

func TestVectorIndexIsIncremental(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	emb := &keywordEmbedder{key: "test-embed", groups: [][]string{{"alpha"}, {"beta"}}}
	s.SetEmbedder(emb)
	write(t, dir, "a.txt", "alpha")
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if emb.embedded != 1 || countEmbeddings(t, s) != 1 {
		t.Fatalf("first index: embedded=%d rows=%d", emb.embedded, countEmbeddings(t, s))
	}
	// An unchanged reindex reuses the stored vector instead of re-embedding.
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if emb.embedded != 1 || countEmbeddings(t, s) != 1 {
		t.Fatalf("reindex re-embedded: embedded=%d rows=%d", emb.embedded, countEmbeddings(t, s))
	}
	// An edit re-embeds only the changed chunk and replaces its row.
	write(t, dir, "a.txt", "beta")
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if emb.embedded != 2 || countEmbeddings(t, s) != 1 {
		t.Fatalf("edit: embedded=%d rows=%d", emb.embedded, countEmbeddings(t, s))
	}
	// A removed file drops its vector.
	write(t, dir, "b.txt", "alpha")
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if countEmbeddings(t, s) != 2 {
		t.Fatalf("added file not embedded: rows=%d", countEmbeddings(t, s))
	}
	if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if countEmbeddings(t, s) != 1 {
		t.Fatalf("removed file kept its vector: rows=%d", countEmbeddings(t, s))
	}
	// Disabling the embedder clears every stored vector for the root.
	s.SetEmbedder(nil)
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if countEmbeddings(t, s) != 0 {
		t.Fatalf("disabled embedder kept vectors: rows=%d", countEmbeddings(t, s))
	}
}

func TestRevokeClearsVectors(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	s.SetEmbedder(&keywordEmbedder{key: "test-embed", groups: [][]string{{"alpha"}}})
	write(t, dir, "a.txt", "alpha")
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if countEmbeddings(t, s) != 1 {
		t.Fatalf("rows=%d", countEmbeddings(t, s))
	}
	if err := s.Revoke(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	if countEmbeddings(t, s) != 0 {
		t.Fatalf("revoke kept vectors: rows=%d", countEmbeddings(t, s))
	}
}

func TestVectorFallbackWhenFTSEmpty(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	grants := map[string]string{"root": dir}
	write(t, dir, "pets.md", "felines are wonderful companions")
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	// No keyword overlaps "felines", so pure FTS finds nothing.
	if got, err := s.SearchPrompt(t.Context(), "cats and kittens", grants, 5); err != nil || len(got) != 0 {
		t.Fatalf("baseline = %+v %v", got, err)
	}
	// A synonym-aware embedder recovers the document through the vector scan.
	s.SetEmbedder(&keywordEmbedder{key: "test-embed", groups: [][]string{{"cat", "kitten", "feline"}}})
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	got, err := s.SearchPrompt(t.Context(), "cats and kittens", grants, 5)
	if err != nil || len(got) != 1 || got[0].Path != "pets.md" {
		t.Fatalf("vector fallback = %+v %v", got, err)
	}
}

func TestSearchFallsBackWhenEmbeddingFails(t *testing.T) {
	s, dir := newStore(t), t.TempDir()
	grants := map[string]string{"root": dir}
	emb := &keywordEmbedder{key: "test-embed", groups: [][]string{{"alpha"}}}
	s.SetEmbedder(emb)
	write(t, dir, "note.md", "alpha release notes")
	if _, err := s.Index(t.Context(), "root", dir); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SearchPrompt(t.Context(), "alpha", grants, 5); err != nil || len(got) != 1 {
		t.Fatalf("hybrid = %+v %v", got, err)
	}
	// A failing embedder must not hide the keyword hit.
	emb.fail = true
	if got, err := s.SearchPrompt(t.Context(), "alpha", grants, 5); err != nil || len(got) != 1 || got[0].Path != "note.md" {
		t.Fatalf("fallback = %+v %v", got, err)
	}
}

func TestRelevantMemoriesUsesVectors(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	for _, text := range []string{"用户喜欢 Go 语言", "早餐喝咖啡", "周五开会"} {
		if _, err := s.CreateMemory(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	// Without embeddings, a term that appears in no memory ("golang") matches
	// nothing through the keyword path.
	if got, err := s.RelevantMemories(ctx, "golang", 1); err != nil || len(got) != 0 {
		t.Fatalf("keyword baseline = %+v %v", got, err)
	}
	emb := &keywordEmbedder{key: "test-embed", groups: [][]string{{"go", "golang"}, {"咖啡"}, {"开会", "会议"}}}
	s.SetEmbedder(emb)
	got, err := s.RelevantMemories(ctx, "golang", 1)
	if err != nil || len(got) != 1 || got[0].Text != "用户喜欢 Go 语言" {
		t.Fatalf("vector memory ranking = %+v %v", got, err)
	}
	// When the embedder is unavailable the keyword path still applies.
	emb.fail = true
	if _, err := s.RelevantMemories(ctx, "golang", 1); err != nil {
		t.Fatalf("keyword fallback errored: %v", err)
	}
}

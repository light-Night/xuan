package knowledge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Embedder is a local-only vector source. A nil embedder degrades the store to
// pure FTS; the policy layer is responsible for never wiring a cloud embedder.
type Embedder interface {
	Model() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

const (
	embedBatch    = 32  // texts per index request
	maxEmbedTexts = 512 // matches providers.Embed's per-request bound
	// Embedding every chunk of a large root would be slow, so a local vector
	// index is a bounded coarse rerank on top of FTS.
	maxEmbedChunks = 4000
	coarseK        = 200 // FTS candidates fed into the vector rerank
	rrfK           = 60  // Reciprocal Rank Fusion constant
	vectorScanCap  = 5000
)

// chunkKey identifies a citation unit. It is unique across roots because it is
// prefixed with the root ID; a long paragraph collapses to one unit.
func chunkKey(root, path string, paragraph int) string {
	return root + "\x00" + path + "\x00" + strconv.Itoa(paragraph)
}

func encodeVec(vec []float32) []byte {
	b := make([]byte, len(vec)*4)
	for i, f := range vec {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeVec(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	vec := make([]float32, len(b)/4)
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return vec
}

// cosine returns a similarity in [-1, 1], or 0 for a dimension mismatch or a
// zero vector. Model-specific scaling does not matter for ranking.
func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func (s *Store) currentEmbedder() Embedder {
	s.embedMu.RLock()
	defer s.embedMu.RUnlock()
	return s.embedder
}

// embedItem is one pending vector for a citation unit.
type embedItem struct {
	key, path, text string
	paragraph       int
	digest          []byte
}

// embedDocs refreshes the vector index for one root. Unchanged chunks keep
// their existing vector, so a restart does not re-embed everything. It is
// best-effort: any failure leaves the FTS index intact.
func (s *Store) embedDocs(ctx context.Context, id, dir string, docs []document) {
	emb := s.currentEmbedder()
	if emb == nil {
		// A disabled embedder must not leave stale vectors behind.
		_, _ = s.db.ExecContext(context.WithoutCancel(ctx), `DELETE FROM knowledge_embeddings WHERE root = ?`, id)
		return
	}
	model := emb.Model()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM knowledge_embeddings WHERE root = ? AND model <> ?`, id, model); err != nil {
		return
	}
	reuse := map[string][]byte{}
	rows, err := s.db.QueryContext(ctx, `SELECT chunk_key, digest FROM knowledge_embeddings WHERE root = ? AND model = ?`, id, model)
	if err != nil {
		return
	}
	for rows.Next() {
		var key string
		var digest []byte
		if rows.Scan(&key, &digest) == nil {
			reuse[key] = digest
		}
	}
	rows.Close()
	if ctx.Err() != nil {
		return
	}
	var items []embedItem
	present := map[string]bool{}
	for _, doc := range docs {
		for paragraph, text := range chunks(doc.text) {
			key := chunkKey(id, doc.path, paragraph)
			if present[key] {
				continue // a long paragraph yields several chunks per citation unit
			}
			present[key] = true
			if bytes.Equal(reuse[key], doc.digest[:]) || len(items) >= maxEmbedChunks {
				continue
			}
			items = append(items, embedItem{key, doc.path, text, paragraph, doc.digest[:]})
		}
	}
	for key := range reuse {
		if !present[key] {
			_, _ = s.db.ExecContext(ctx, `DELETE FROM knowledge_embeddings WHERE chunk_key = ?`, key)
		}
	}
	for start := 0; start < len(items); start += embedBatch {
		if ctx.Err() != nil {
			return
		}
		end := min(start+embedBatch, len(items))
		batch := items[start:end]
		texts := make([]string, len(batch))
		for i, it := range batch {
			texts[i] = it.text
		}
		vecs, err := emb.Embed(ctx, texts)
		if err != nil || len(vecs) != len(batch) {
			return
		}
		if err := s.putEmbeddings(ctx, id, dir, model, batch, vecs); err != nil {
			return
		}
	}
}

func (s *Store) putEmbeddings(ctx context.Context, id, dir, model string, batch []embedItem, vecs [][]float32) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO knowledge_embeddings
		(chunk_key, root, dir, path, paragraph, text, digest, model, vec) VALUES (?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, it := range batch {
		if len(vecs[i]) == 0 {
			continue
		}
		if _, err := stmt.ExecContext(ctx, it.key, id, dir, it.path, it.paragraph,
			it.text, it.digest, model, encodeVec(vecs[i])); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// searchRanked reranks FTS candidates with local embeddings and fuses the two
// rankings with RRF. ok is false only when the query could not be embedded, so
// the caller can fall back to pure FTS.
func (s *Store) searchRanked(ctx context.Context, emb Embedder, query string, args []any, pairs []string, limit int, dir *os.Root, prefix string) ([]Citation, bool) {
	vecs, err := emb.Embed(ctx, []string{query})
	if err != nil || len(vecs) != 1 || len(vecs[0]) == 0 {
		return nil, false
	}
	queryVec := vecs[0]
	stmt := `SELECT root, dir, path, paragraph, text, digest FROM knowledge_fts
		WHERE knowledge_fts MATCH ? AND (root,dir) IN (VALUES ` + strings.Join(pairs, ",") + `)`
	a := append([]any(nil), args...)
	if prefix != "" {
		stmt += ` AND substr(path,1,length(?))=?`
		a = append(a, prefix, prefix)
	}
	stmt += ` ORDER BY rank, rowid LIMIT ?`
	raw, err := s.candidates(ctx, stmt, append(a, coarseK)...)
	if err != nil {
		return nil, false // let the caller surface the error through searchFTS
	}
	if len(raw) == 0 {
		return s.vectorScan(ctx, emb.Model(), queryVec, args, pairs, limit, dir, prefix), true
	}
	type ranked struct {
		cand    candidate
		ftsRank int
	}
	var order []ranked
	seenKey := map[string]bool{}
	for _, c := range raw {
		key := chunkKey(c.Root, c.Path, c.Paragraph)
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		order = append(order, ranked{cand: c, ftsRank: len(order) + 1})
	}
	keys := make([]string, len(order))
	for i := range order {
		keys[i] = chunkKey(order[i].cand.Root, order[i].cand.Path, order[i].cand.Paragraph)
	}
	vectors := s.loadVectors(ctx, emb.Model(), keys)
	idx := make([]int, len(order))
	vecRank := make([]int, len(order))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(x, y int) int {
		return cmp.Compare(cosine(vectors[keys[y]], queryVec), cosine(vectors[keys[x]], queryVec))
	})
	for rank, i := range idx {
		vecRank[i] = rank + 1
	}
	fused := make([]int, len(order))
	for i := range fused {
		fused[i] = i
	}
	score := func(i int) float64 {
		return 1/float64(rrfK+order[i].ftsRank) + 1/float64(rrfK+vecRank[i])
	}
	slices.SortStableFunc(fused, func(x, y int) int { return cmp.Compare(score(y), score(x)) })
	cands := make([]candidate, len(order))
	for i, j := range fused {
		cands[i] = order[j].cand
	}
	return s.verify(ctx, cands, limit, dir, prefix), true
}

func (s *Store) loadVectors(ctx context.Context, model string, keys []string) map[string][]float32 {
	out := map[string][]float32{}
	if len(keys) == 0 {
		return out
	}
	args := make([]any, 0, len(keys)+1)
	args = append(args, model)
	for _, k := range keys {
		args = append(args, k)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT chunk_key, vec FROM knowledge_embeddings
		WHERE model = ? AND chunk_key IN (`+placeholders(len(keys))+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var vec []byte
		if rows.Scan(&key, &vec) == nil {
			out[key] = decodeVec(vec)
		}
	}
	return out
}

// vectorScan is the fallback when FTS finds nothing: rank every stored vector
// of the allowed roots by similarity to the query.
func (s *Store) vectorScan(ctx context.Context, model string, queryVec []float32, args []any, pairs []string, limit int, dir *os.Root, prefix string) []Citation {
	stmt := `SELECT root, dir, path, paragraph, text, digest, vec FROM knowledge_embeddings
		WHERE model = ? AND (root,dir) IN (VALUES ` + strings.Join(pairs, ",") + `)`
	a := make([]any, 0, len(args))
	a = append(a, model)
	a = append(a, args[1:]...) // drop the FTS expression, keep the (root,dir) pairs
	if prefix != "" {
		stmt += ` AND substr(path,1,length(?))=?`
		a = append(a, prefix, prefix)
	}
	stmt += ` LIMIT ?`
	rows, err := s.db.QueryContext(ctx, stmt, append(a, vectorScanCap)...)
	if err != nil {
		return []Citation{}
	}
	defer rows.Close()
	type scored struct {
		cand  candidate
		score float64
	}
	var hits []scored
	for rows.Next() {
		var c candidate
		var raw []byte
		if err := rows.Scan(&c.Root, &c.dir, &c.Path, &c.Paragraph, &c.Text, &c.digest, &raw); err != nil {
			return []Citation{}
		}
		hits = append(hits, scored{c, cosine(decodeVec(raw), queryVec)})
	}
	if rows.Err() != nil {
		return []Citation{}
	}
	slices.SortStableFunc(hits, func(x, y scored) int { return cmp.Compare(y.score, x.score) })
	cands := make([]candidate, len(hits))
	for i, h := range hits {
		cands[i] = h.cand
	}
	return s.verify(ctx, cands, limit, dir, prefix)
}

// verify checks each candidate against the live file (digest) and removes
// duplicate citation units, preserving order.
func (s *Store) verify(ctx context.Context, order []candidate, limit int, dir *os.Root, prefix string) []Citation {
	out := []Citation{}
	verified := map[source]bool{}
	seen := map[location]bool{}
	for _, c := range order {
		if ctx.Err() != nil {
			break
		}
		file := source{c.Root, c.Path, string(c.digest)}
		loc := location{file, c.Paragraph}
		if _, ok := verified[file]; !ok {
			verified[file] = c.current(dir, prefix)
		}
		if verified[file] && !seen[loc] {
			seen[loc] = true
			out = append(out, c.Citation)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// rankMemories embeds the prompt and every memory in one local request and
// returns the most similar. ok is false when embeddings are unavailable.
func (s *Store) rankMemories(ctx context.Context, emb Embedder, prompt string, all []Memory, limit int) ([]Memory, bool) {
	if len(all)+1 > maxEmbedTexts {
		return nil, false
	}
	texts := make([]string, 0, len(all)+1)
	texts = append(texts, prompt)
	for _, m := range all {
		texts = append(texts, m.Text)
	}
	vecs, err := emb.Embed(ctx, texts)
	if err != nil || len(vecs) != len(texts) || len(vecs[0]) == 0 {
		return nil, false
	}
	type scored struct {
		mem   Memory
		score float64
		order int
	}
	hits := make([]scored, len(all))
	for i, m := range all {
		hits[i] = scored{m, cosine(vecs[i+1], vecs[0]), i}
	}
	slices.SortStableFunc(hits, func(a, b scored) int {
		if a.score != b.score {
			return cmp.Compare(b.score, a.score)
		}
		return a.order - b.order
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Memory, len(hits))
	for i, h := range hits {
		out[i] = h.mem
	}
	return out, true
}

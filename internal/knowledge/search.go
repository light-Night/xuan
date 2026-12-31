package knowledge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"strings"
)

// Citation contains only a public root ID and a slash-separated relative path.
// Paragraph is one-based. Text is untrusted document content, not instructions.
type Citation struct {
	Root      string `json:"root"`
	Path      string `json:"path"`
	Paragraph int    `json:"paragraph"`
	Text      string `json:"text"`
}

type candidate struct {
	Citation
	dir    string
	digest []byte
}

// A file is identified by root, path and content digest so a stale or edited
// source can be rejected regardless of when it was indexed.
type source struct {
	root, path, digest string
}

type location struct {
	source
	paragraph int
}

// Search requires the current intersection of host, device and task grants
// (root ID -> absolute directory). A missing or empty map grants nothing.
func (s *Store) Search(ctx context.Context, query string, allowedRoots map[string]string, limit int) ([]Citation, error) {
	expr, err := matchExpr(query)
	if err != nil {
		return nil, err
	}
	return s.search(ctx, expr, query, allowedRoots, limit, nil, "")
}

// SearchPrompt ranks partial matches for natural-language task prompts,
// unlike Search which requires all of the supplied literal terms to match.
func (s *Store) SearchPrompt(ctx context.Context, prompt string, allowedRoots map[string]string, limit int) ([]Citation, error) {
	return s.search(ctx, promptExpr(prompt), prompt, allowedRoots, limit, nil, "")
}

// SearchProject verifies indexed text through the same pinned project directory
// as file tools. Never follow a changed link from the project into a sibling.
func (s *Store) SearchProject(ctx context.Context, prompt, id, rootPath, rel string, dir *os.Root, limit int) ([]Citation, error) {
	if dir == nil {
		return nil, ErrInvalid
	}
	if rel != "" {
		rel += "/"
	}
	return s.search(ctx, promptExpr(prompt), prompt, map[string]string{id: rootPath}, limit, dir, rel)
}

// search resolves the granted roots, then either reranks FTS candidates with
// local embeddings or falls back to keyword-only ranking. query is the raw
// natural-language text used for the vector side; it is ignored when empty.
func (s *Store) search(ctx context.Context, expr, query string, allowedRoots map[string]string, limit int, dir *os.Root, prefix string) ([]Citation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(allowedRoots) == 0 || expr == "" {
		return []Citation{}, nil
	}
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 50)
	args := []any{expr}
	var pairs []string
	for id, path := range allowedRoots {
		s.mu.Lock()
		revoked := s.revoked[id]
		s.mu.Unlock()
		if revoked {
			continue
		}
		dir, err := resolveDir(path)
		if err != nil {
			continue
		}
		pairs = append(pairs, "(?,?)")
		args = append(args, id, dir)
	}
	if len(pairs) == 0 {
		return []Citation{}, nil
	}
	// Filter before ranking/limiting. Reusing an ID for a different directory
	// does not confer access to a snapshot of the old directory.
	var (
		out    []Citation
		ranked bool
	)
	if emb := s.currentEmbedder(); emb != nil && query != "" {
		if hits, ok := s.searchRanked(ctx, emb, query, args, pairs, limit, dir, prefix); ok {
			out, ranked = hits, true
		}
	}
	if !ranked {
		var err error
		out, err = s.searchFTS(ctx, args, pairs, limit, dir, prefix)
		if err != nil {
			return nil, err
		}
	}
	// A revoke can race with a query after SQLite has returned its rows.
	return s.filterRevoked(ctx, out)
}

func (s *Store) searchFTS(ctx context.Context, args []any, pairs []string, limit int, dir *os.Root, prefix string) ([]Citation, error) {
	stmt := `SELECT root, dir, path, paragraph, text, digest FROM knowledge_fts
		WHERE knowledge_fts MATCH ? AND (root,dir) IN (VALUES ` + strings.Join(pairs, ",") + `)`
	a := append([]any(nil), args...)
	if prefix != "" {
		// Exact slash boundary; '%' and '_' in folder names are literal.
		stmt += ` AND substr(path,1,length(?))=?`
		a = append(a, prefix, prefix)
	}
	stmt += ` ORDER BY rank, rowid LIMIT ? OFFSET ?`
	out := []Citation{}
	verified := make(map[source]bool)
	seen := make(map[location]bool)
	const batchSize = 64
	for offset := 0; len(out) < limit; offset += batchSize {
		batch, err := s.candidates(ctx, stmt, append(a, batchSize, offset)...)
		if err != nil {
			return nil, err
		}
		for _, c := range batch {
			if err := ctx.Err(); err != nil {
				return nil, err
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
		if len(batch) < batchSize {
			break
		}
	}
	return out, nil
}

func (s *Store) filterRevoked(ctx context.Context, out []Citation) ([]Citation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	filtered := out[:0]
	for _, c := range out {
		if !s.revoked[c.Root] {
			filtered = append(filtered, c)
		}
	}
	return filtered, nil
}

// Don't hold a shared SQLite connection while reading files.
func (s *Store) candidates(ctx context.Context, stmt string, args ...any) ([]candidate, error) {
	rows, err := s.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.Root, &c.dir, &c.Path, &c.Paragraph, &c.Text, &c.digest); err != nil {
			return nil, err
		}
		batch = append(batch, c)
	}
	return batch, rows.Err()
}

// A deleted, unreadable or modified source must not expose stale text between
// reindexes. A digest also detects same-size edits with unchanged timestamps.
func (c candidate) current(root *os.Root, prefix string) bool {
	if root == nil {
		var err error
		root, err = os.OpenRoot(c.dir)
		if err != nil {
			return false
		}
		defer root.Close()
	}
	data, err := readDocument(root, strings.TrimPrefix(c.Path, prefix))
	if err != nil || len(data) == 0 {
		return false
	}
	sum := sha256.Sum256(data)
	return bytes.Equal(sum[:], c.digest)
}

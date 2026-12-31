// Package knowledge stores confirmed memories separately from searchable
// document excerpts. It does not grant filesystem access or modify chat history.
package knowledge

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalid  = errors.New("invalid knowledge input")
	ErrNotFound = errors.New("memory not found")
)

// Store uses the host's SQLite connection pool. Share one Store per database
// so revocation can also interrupt in-progress indexing jobs.
type Store struct {
	db *sql.DB

	mu      sync.Mutex
	jobs    map[string]*indexJob
	revoked map[string]bool

	embedMu  sync.RWMutex
	embedder Embedder
}

// SetEmbedder swaps the local vector source. A nil embedder disables hybrid
// retrieval and clears stored vectors on the next index; it never fails a
// query, which always degrades to pure FTS.
func (s *Store) SetEmbedder(emb Embedder) {
	s.embedMu.Lock()
	defer s.embedMu.Unlock()
	s.embedder = emb
}

func New(db *sql.DB) (*Store, error) {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS knowledge_memories (
			id TEXT PRIMARY KEY,
			text TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS knowledge_memory_candidates (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			text TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			status TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS knowledge_memory_candidates_status
			ON knowledge_memory_candidates(status, created_at);
		CREATE VIRTUAL TABLE IF NOT EXISTS knowledge_fts USING fts5(
			terms, root UNINDEXED, dir UNINDEXED, path UNINDEXED, paragraph UNINDEXED,
			text UNINDEXED, digest UNINDEXED, tokenize='unicode61'
		);
		CREATE TABLE IF NOT EXISTS knowledge_embeddings (
			chunk_key TEXT PRIMARY KEY,
			root TEXT NOT NULL,
			dir TEXT NOT NULL,
			path TEXT NOT NULL,
			paragraph INTEGER NOT NULL,
			text TEXT NOT NULL,
			digest BLOB,
			model TEXT NOT NULL,
			vec BLOB NOT NULL
		);
		CREATE INDEX IF NOT EXISTS knowledge_embeddings_root
			ON knowledge_embeddings(root, model);
		-- Remove old token entries on deletion instead of waiting for a merge.
		INSERT INTO knowledge_fts(knowledge_fts, rank) VALUES ('secure-delete', 1);`)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, jobs: make(map[string]*indexJob), revoked: make(map[string]bool)}, nil
}

// Memory is a user-confirmed entry, never inferred from messages or documents.
type Memory struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func scanMemory(row interface{ Scan(...any) error }) (Memory, error) {
	var m Memory
	var created, updated int64
	err := row.Scan(&m.ID, &m.Text, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	if err != nil {
		return Memory{}, err
	}
	m.CreatedAt = time.UnixMicro(created).UTC()
	m.UpdatedAt = time.UnixMicro(updated).UTC()
	return m, nil
}

func (s *Store) ListMemories(ctx context.Context) ([]Memory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, text, created_at, updated_at
		FROM knowledge_memories ORDER BY updated_at DESC, rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	memories := []Memory{}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		memories = append(memories, m)
	}
	return memories, rows.Err()
}

// RelevantMemories returns up to limit memories most relevant to prompt.
// When the total count is already within limit, all memories are returned.
func (s *Store) RelevantMemories(ctx context.Context, prompt string, limit int) ([]Memory, error) {
	all, err := s.ListMemories(ctx)
	if err != nil || limit <= 0 || len(all) <= limit {
		return all, err
	}
	if emb := s.currentEmbedder(); emb != nil && prompt != "" {
		if ranked, ok := s.rankMemories(ctx, emb, prompt, all, limit); ok {
			return ranked, nil
		}
	}
	terms := promptTerms(prompt)
	if len(terms) == 0 {
		return all[:limit], nil
	}
	type scored struct {
		mem   Memory
		score int
		order int
	}
	var matched []scored
	for i, m := range all {
		lower := strings.ToLower(m.Text)
		hits := 0
		for _, term := range terms {
			if strings.Contains(lower, term) {
				hits++
			}
		}
		if hits > 0 {
			matched = append(matched, scored{mem: m, score: hits, order: i})
		}
	}
	slices.SortFunc(matched, func(a, b scored) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return a.order - b.order
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}
	out := make([]Memory, len(matched))
	for i, item := range matched {
		out[i] = item.mem
	}
	return out, nil
}

func validText(text string) bool {
	return text != "" && len(text) <= 16<<10 && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// CreateMemory and UpdateMemory must only be called on explicit user action.
func (s *Store) CreateMemory(ctx context.Context, text string) (Memory, error) {
	text = strings.TrimSpace(text)
	if !validText(text) {
		return Memory{}, ErrInvalid
	}
	now := time.Now().UnixMicro()
	return scanMemory(s.db.QueryRowContext(ctx, `INSERT INTO knowledge_memories
		(id, text, created_at, updated_at) VALUES (?, ?, ?, ?)
		RETURNING id, text, created_at, updated_at`, rand.Text(), text, now, now))
}

func (s *Store) UpdateMemory(ctx context.Context, id, text string) (Memory, error) {
	text = strings.TrimSpace(text)
	if !validText(text) || id == "" {
		return Memory{}, ErrInvalid
	}
	return scanMemory(s.db.QueryRowContext(ctx, `UPDATE knowledge_memories
		SET text = ?, updated_at = ? WHERE id = ?
		RETURNING id, text, created_at, updated_at`, text, time.Now().UnixMicro(), id))
}

func (s *Store) DeleteMemory(ctx context.Context, id string) error {
	if id == "" {
		return ErrInvalid
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM knowledge_memories WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// MemoryCandidate is a machine-suggested fact awaiting explicit user
// confirmation. It is never promoted into knowledge_memories on its own.
type MemoryCandidate struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"taskId"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
	Status    string    `json:"status"`
}

func normalizeText(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), ""))
}

// SuggestMemories records rule-derived candidate facts for a task. Candidates
// that duplicate a pending candidate or a confirmed memory are skipped, so a
// repeated request does not pile up identical prompts.
func (s *Store) SuggestMemories(ctx context.Context, taskID string, texts []string) (int, error) {
	if taskID == "" || len(texts) == 0 {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT text FROM knowledge_memories
		UNION ALL SELECT text FROM knowledge_memory_candidates WHERE status = 'pending'`)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			rows.Close()
			return 0, err
		}
		seen[normalizeText(text)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	added := 0
	for _, text := range texts {
		text = strings.TrimSpace(text)
		key := normalizeText(text)
		if !validText(text) || seen[key] {
			continue
		}
		seen[key] = true
		if _, err := s.db.ExecContext(ctx, `INSERT INTO knowledge_memory_candidates
			(id, task_id, text, created_at, status) VALUES (?, ?, ?, ?, 'pending')`,
			rand.Text(), taskID, text, time.Now().UnixMicro()); err != nil {
			return added, err
		}
		added++
	}
	return added, nil
}

// ListCandidates returns pending candidates, newest last so a card can show
// them in the order the user asked.
func (s *Store) ListCandidates(ctx context.Context) ([]MemoryCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, task_id, text, created_at, status
		FROM knowledge_memory_candidates WHERE status = 'pending'
		ORDER BY created_at ASC, rowid ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemoryCandidate{}
	for rows.Next() {
		var c MemoryCandidate
		var created int64
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Text, &created, &c.Status); err != nil {
			return nil, err
		}
		c.CreatedAt = time.UnixMicro(created).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConfirmCandidate is the only path from a suggestion to a stored memory. It
// runs as one transaction so a candidate can never be confirmed twice.
func (s *Store) ConfirmCandidate(ctx context.Context, id string) (Memory, error) {
	if id == "" {
		return Memory{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	var text string
	err = tx.QueryRowContext(ctx, `SELECT text FROM knowledge_memory_candidates
		WHERE id = ? AND status = 'pending'`, id).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	if err != nil {
		return Memory{}, err
	}
	now := time.Now().UnixMicro()
	m, err := scanMemory(tx.QueryRowContext(ctx, `INSERT INTO knowledge_memories
		(id, text, created_at, updated_at) VALUES (?, ?, ?, ?)
		RETURNING id, text, created_at, updated_at`, rand.Text(), text, now, now))
	if err != nil {
		return Memory{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE knowledge_memory_candidates
		SET status = 'confirmed' WHERE id = ?`, id); err != nil {
		return Memory{}, err
	}
	if err := tx.Commit(); err != nil {
		return Memory{}, err
	}
	return m, nil
}

func (s *Store) DismissCandidate(ctx context.Context, id string) error {
	if id == "" {
		return ErrInvalid
	}
	result, err := s.db.ExecContext(ctx, `UPDATE knowledge_memory_candidates
		SET status = 'dismissed' WHERE id = ? AND status = 'pending'`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

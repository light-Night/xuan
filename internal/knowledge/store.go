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
}

func New(db *sql.DB) (*Store, error) {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS knowledge_memories (
			id TEXT PRIMARY KEY,
			text TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE VIRTUAL TABLE IF NOT EXISTS knowledge_fts USING fts5(
			terms, root UNINDEXED, dir UNINDEXED, path UNINDEXED, paragraph UNINDEXED,
			text UNINDEXED, digest UNINDEXED, tokenize='unicode61'
		);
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

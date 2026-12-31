package knowledge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	maxFileBytes = 2 << 20
	maxRootBytes = 32 << 20
	maxChunks    = 50000
)

type indexJob struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Index atomically replaces the snapshot for a trusted Mac-configured root.
// It returns the number of nonempty text/Markdown files indexed. The caller
// must remove the grant before calling Revoke and not queue new work for it.
func (s *Store) Index(ctx context.Context, id, path string) (count int, err error) {
	if !validText(id) || !filepath.IsAbs(path) {
		return 0, ErrInvalid
	}
	s.mu.Lock()
	if s.jobs[id] != nil {
		s.mu.Unlock()
		return 0, errors.New("index already in progress for root")
	}
	ctx, cancel := context.WithCancel(ctx)
	job := &indexJob{cancel, make(chan struct{})}
	s.jobs[id] = job
	s.mu.Unlock()
	defer func() {
		// Signal only after replace has committed or rolled back. Revoke may
		// already hold mu while it waits to remove the snapshot.
		close(job.done)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err == nil && ctx.Err() == nil {
			delete(s.revoked, id)
		}
		delete(s.jobs, id)
		cancel()
	}()

	dir, err := resolveDir(path)
	if err != nil {
		return 0, err
	}
	docs, err := collect(ctx, dir)
	if err != nil {
		return 0, err
	}
	if err = s.replace(ctx, id, dir, docs); err != nil {
		return 0, err
	}
	// Refresh the local vector index. Best-effort: a failure (e.g. the local
	// embedding model is unavailable) leaves keyword search fully working.
	s.embedDocs(ctx, id, dir, docs)
	return len(docs), nil
}

// Revoke removes all document data for id even if the directory no longer
// exists. It never removes user-authored memories or historical answers.
func (s *Store) Revoke(ctx context.Context, id string) error {
	if !validText(id) {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked[id] = true // also fail closed if cleanup fails and needs retrying
	if job := s.jobs[id]; job != nil {
		job.cancel()
		select {
		case <-job.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM knowledge_embeddings WHERE root = ?`, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM knowledge_fts WHERE root = ?`, id)
	return err
}

func resolveDir(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) == string(filepath.Separator) {
		return "", ErrInvalid
	}
	path = filepath.Clean(path)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() { // reject a symlink replacing a configured root
		return "", ErrInvalid
	}
	return filepath.EvalSymlinks(path)
}

type document struct {
	path   string
	text   string
	digest [sha256.Size]byte
}

// Stage a bounded snapshot before taking a SQLite write lock. WalkDir skips
// symlinks; os.Root also confines opens if a path changes during the walk.
func collect(ctx context.Context, dir string) ([]document, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var docs []document
	var size int
	err = fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.IsDir() {
			if base := e.Name(); base == ".git" || base == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() || !utf8.ValidString(name) {
			return nil
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".md", ".markdown", ".txt":
		default:
			return nil
		}
		data, err := readDocument(root, name)
		if err != nil {
			return nil
		}
		if len(bytes.TrimSpace(data)) == 0 || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		size += len(data)
		if size > maxRootBytes || len(docs) >= maxChunks {
			return errors.New("knowledge root exceeds indexing budget")
		}
		docs = append(docs, document{name, string(data), sha256.Sum256(data)})
		return nil
	})
	return docs, err
}

func readDocument(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return nil, err
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil || len(data) > maxFileBytes {
		return nil, err
	}
	return data, nil
}

func (s *Store) replace(ctx context.Context, id, dir string, docs []document) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_fts WHERE root = ?`, id); err != nil {
		return err
	}
	insert, err := tx.PrepareContext(ctx, `INSERT INTO knowledge_fts
		(terms,root,dir,path,paragraph,text,digest) VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	count := 0
	for _, doc := range docs {
		named := false
		for paragraph, text := range chunks(doc.text) {
			if !named {
				// A separate entry lets the file and folder names match without
				// ranking every paragraph of the file. It cites the opening text.
				named = true
				count++
				name := strings.TrimSuffix(doc.path, filepath.Ext(doc.path))
				if _, err := insert.ExecContext(ctx, tokenize(name), id, dir, doc.path, paragraph, text, doc.digest[:]); err != nil {
					return err
				}
			}
			count++
			if count > maxChunks {
				return errors.New("too many knowledge chunks")
			}
			if _, err := insert.ExecContext(ctx, tokenize(text), id, dir, doc.path, paragraph, text, doc.digest[:]); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

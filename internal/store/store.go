// Package store commits each task snapshot, replay event and audit record in
// one SQLite transaction. Browser disconnects never affect a running task.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Task struct {
	ID          string     `json:"id"`
	DeviceID    string     `json:"deviceId"`
	ParentID    string     `json:"parentId"`
	Project     *Project   `json:"project,omitempty"`
	Prompt      string     `json:"prompt"`
	Model       string     `json:"model"`
	LocalOnly   bool       `json:"localOnly"`
	Permissions []string   `json:"permissions"`
	Roots       []string   `json:"roots"`
	UseMemory   bool       `json:"useMemory"`
	Steps       []string   `json:"steps"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason"`
	Answer      string     `json:"answer"`
	Error       string     `json:"error"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	Citations   []Citation `json:"citations"`
	Approval    *Approval  `json:"approval"`
}

type Citation struct {
	Root      string `json:"root"`
	Path      string `json:"path"`
	Paragraph int    `json:"paragraph"`
	Text      string `json:"text"`
}

type Approval struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Summary   string    `json:"summary"`
	Detail    string    `json:"detail"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Event struct {
	Seq    int64  `json:"seq"`
	TaskID string `json:"taskId"`
	Type   string `json:"type"`
	Task   *Task  `json:"task,omitempty"`
	Text   string `json:"text,omitempty"`
}

type Audit struct {
	Seq     int64     `json:"seq"`
	At      time.Time `json:"at"`
	Type    string    `json:"type"`
	Summary string    `json:"summary"`
}

type Store struct {
	DB   *sql.DB
	mu   sync.Mutex
	wake chan struct{}
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{DB: db, wake: make(chan struct{})}
	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		PRAGMA busy_timeout=5000;
		CREATE TABLE IF NOT EXISTS tasks(id TEXT PRIMARY KEY, snapshot BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS projects(
			id TEXT PRIMARY KEY, name TEXT NOT NULL, root TEXT NOT NULL,
			path TEXT NOT NULL, binding TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS events(
			seq INTEGER PRIMARY KEY AUTOINCREMENT, task TEXT NOT NULL, payload BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS audit(
			seq INTEGER PRIMARY KEY, task TEXT NOT NULL, at TEXT NOT NULL, kind TEXT NOT NULL, summary TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS task_audit ON audit(task, seq);
		CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY, config BLOB NOT NULL);
	`)
	if err == nil {
		err = s.recover()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) recover() error {
	tasks, _, err := s.List(context.Background())
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Status == "running" || t.Status == "waiting" {
			t.Status, t.Approval = "interrupted", nil
			t.Error = "服务中断，外部操作结果可能未知，未自动重试"
			if err := s.Save(&t, t.Status, t.Error); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) Get(ctx context.Context, id string) (t Task, err error) {
	var data []byte
	if err = s.DB.QueryRowContext(ctx, `SELECT snapshot FROM tasks WHERE id=?`, id).Scan(&data); err == nil {
		err = json.Unmarshal(data, &t)
	}
	return
}

// A task keeps a display snapshot. Only the projects table holds the directory
// binding, which must be checked against the current host policy on reuse.
type Project struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Root    string `json:"root"`
	Path    string `json:"path"`
	Binding string `json:"-"`
}

func (s *Store) CreateProject(ctx context.Context, p Project) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO projects(id,name,root,path,binding) VALUES(?,?,?,?,?)`,
		p.ID, p.Name, p.Root, p.Path, p.Binding)
	return err
}

func (s *Store) Project(ctx context.Context, id string) (p Project, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT id,name,root,path,binding FROM projects WHERE id=?`, id).
		Scan(&p.ID, &p.Name, &p.Root, &p.Path, &p.Binding)
	return
}

func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,root,path,binding FROM projects ORDER BY rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Root, &p.Path, &p.Binding); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// List returns a consistent stream cursor; no change can slip between
// fetching the tasks and subscribing from that cursor.
func (s *Store) List(ctx context.Context) ([]Task, int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var seq int64
	if err := tx.QueryRow(`SELECT coalesce(max(seq),0) FROM events`).Scan(&seq); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(`SELECT snapshot FROM tasks ORDER BY rowid DESC`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	tasks := []Task{}
	for rows.Next() {
		var data []byte
		var t Task
		if err := rows.Scan(&data); err != nil {
			return nil, 0, err
		}
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, 0, err
		}
		tasks = append(tasks, t)
	}
	return tasks, seq, rows.Err()
}

// Save's summary must be a safe description, never prompt or tool contents.
func (s *Store) Save(t *Task, kind, summary string) error {
	return s.persist(t, Event{TaskID: t.ID, Type: "task", Task: t}, kind, summary)
}

func (s *Store) Delta(t *Task, text string) error {
	t.Answer += text
	return s.persist(t, Event{TaskID: t.ID, Type: "delta", Text: text}, "", "")
}

func (s *Store) persist(t *Task, event Event, kind, summary string) error {
	t.UpdatedAt = time.Now().UTC()
	// The live controller supplies approval details to the requesting device
	// only. Never persist diffs, outgoing messages or executable grants.
	snapshot := *t
	snapshot.Approval = nil
	if event.Task != nil {
		event.Task = &snapshot
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO tasks(id,snapshot) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET snapshot=excluded.snapshot`, t.ID, data); err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT INTO events(task,payload) VALUES(?,?)`, t.ID, payload)
	if err != nil {
		return err
	}
	if kind != "" {
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO audit VALUES(?,?,?,?,?)`, id, t.ID, t.UpdatedAt.Format(time.RFC3339Nano), kind, summary); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	close(s.wake)
	s.wake = make(chan struct{})
	s.mu.Unlock()
	return nil
}

func (s *Store) Events(ctx context.Context, after int64) ([]Event, <-chan struct{}, error) {
	s.mu.Lock()
	wake := s.wake
	s.mu.Unlock()
	rows, err := s.DB.QueryContext(ctx, `SELECT seq,payload FROM events WHERE seq>? ORDER BY seq LIMIT 32`, after)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var seq int64
		var data []byte
		var e Event
		if err := rows.Scan(&seq, &data); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(data, &e); err != nil {
			return nil, nil, err
		}
		e.Seq = seq
		events = append(events, e)
	}
	return events, wake, rows.Err()
}

func (s *Store) Audit(ctx context.Context, id string) ([]Audit, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT seq,at,kind,summary FROM audit WHERE task=? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Audit{}
	for rows.Next() {
		var a Audit
		var at string
		if err := rows.Scan(&a.Seq, &at, &a.Type, &a.Summary); err != nil {
			return nil, err
		}
		a.At, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

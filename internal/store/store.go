// Package store commits each task snapshot, replay event and audit record in
// one SQLite transaction. Browser disconnects never affect a running task.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type TokenUsage struct {
	PromptTokens     int  `json:"promptTokens"`
	CompletionTokens int  `json:"completionTokens"`
	TotalTokens      int  `json:"totalTokens"`
	ContextTokens    int  `json:"contextTokens,omitempty"`
	Estimated        bool `json:"estimated,omitempty"`
}

type PlanStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Skill is a reusable instruction template. Built-in skills are defined by the
// daemon and never persisted; custom skills live in the skills table.
type Skill struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Keywords     []string `json:"keywords"`
	Instructions string   `json:"instructions"`
	Scaffold     string   `json:"scaffold,omitempty"`
	BuiltIn      bool     `json:"builtin"`
}

// Attachment is text the user handed over with one turn. It lives inside the
// task snapshot so a retry or an edit reproduces the same prompt, and it
// inherits the task's visibility instead of granting access to a file path.
type Attachment struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type Task struct {
	ID          string       `json:"id"`
	DeviceID    string       `json:"deviceId"`
	ParentID    string       `json:"parentId"`
	Project     *Project     `json:"project,omitempty"`
	Prompt      string       `json:"prompt"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Model       string       `json:"model"`
	LocalOnly   bool         `json:"localOnly"`
	Permissions []string     `json:"permissions"`
	Roots       []string     `json:"roots"`
	UseMemory   bool         `json:"useMemory"`
	Fast        bool         `json:"fast,omitempty"`
	// Compact marks a turn that only condenses the conversation before it.
	Compact bool `json:"compact,omitempty"`
	// CarryFrom names the last turn of another conversation to take notes from.
	CarryFrom string `json:"carryFrom,omitempty"`
	// Summary replaces every turn before this one in later requests.
	Summary   string      `json:"summary,omitempty"`
	Skill     *Skill      `json:"skill,omitempty"`
	Steps     []string    `json:"steps"`
	Plan      []PlanStep  `json:"plan,omitempty"`
	Status    string      `json:"status"`
	Reason    string      `json:"reason"`
	Thinking  string      `json:"thinking,omitempty"`
	Answer    string      `json:"answer"`
	Error     string      `json:"error"`
	CreatedAt time.Time   `json:"createdAt"`
	UpdatedAt time.Time   `json:"updatedAt"`
	Citations []Citation  `json:"citations"`
	Approval  *Approval   `json:"approval"`
	Usage     *TokenUsage `json:"usage,omitempty"`
}

type Citation struct {
	Root      string `json:"root"`
	Path      string `json:"path"`
	Paragraph int    `json:"paragraph"`
	Text      string `json:"text"`
}

type Approval struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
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
		CREATE TABLE IF NOT EXISTS token_usage(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL,
			at_ms INTEGER NOT NULL,
			model_id TEXT NOT NULL,
			model_name TEXT NOT NULL,
			model TEXT NOT NULL,
			provider TEXT NOT NULL,
			local INTEGER NOT NULL,
			prompt_tokens INTEGER NOT NULL,
			completion_tokens INTEGER NOT NULL,
			total_tokens INTEGER NOT NULL,
			estimated INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS token_usage_at ON token_usage(at_ms);
		CREATE INDEX IF NOT EXISTS token_usage_model ON token_usage(model_id, at_ms);
		CREATE TABLE IF NOT EXISTS skills(
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT NOT NULL,
			keywords TEXT NOT NULL,
			instructions TEXT NOT NULL,
			scaffold TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS schedules(
			id TEXT PRIMARY KEY,
			device_id TEXT NOT NULL,
			cron TEXT NOT NULL,
			prompt TEXT NOT NULL,
			model TEXT NOT NULL,
			local_only INTEGER NOT NULL,
			permissions TEXT NOT NULL,
			roots TEXT NOT NULL,
			project_id TEXT NOT NULL,
			unattended INTEGER NOT NULL,
			enabled INTEGER NOT NULL,
			next_run_at INTEGER NOT NULL,
			last_run_at INTEGER NOT NULL,
			last_task_id TEXT NOT NULL,
			last_status TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS schedules_due ON schedules(enabled, next_run_at);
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

// Skills returns user-defined skills newest-first. Built-in skills are
// supplied by the daemon and are not stored here.
func (s *Store) Skills(ctx context.Context) ([]Skill, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,description,keywords,instructions,scaffold FROM skills ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Skill{}
	for rows.Next() {
		var skill Skill
		var keywords []byte
		if err := rows.Scan(&skill.ID, &skill.Name, &skill.Description, &keywords, &skill.Instructions, &skill.Scaffold); err != nil {
			return nil, err
		}
		if len(keywords) > 0 {
			if err := json.Unmarshal(keywords, &skill.Keywords); err != nil {
				return nil, err
			}
		}
		out = append(out, skill)
	}
	return out, rows.Err()
}

func (s *Store) CreateSkill(ctx context.Context, skill Skill) error {
	keywords, err := json.Marshal(skill.Keywords)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx,
		`INSERT INTO skills(id,name,description,keywords,instructions,scaffold,created_at) VALUES(?,?,?,?,?,?,?)`,
		skill.ID, skill.Name, skill.Description, keywords, skill.Instructions, skill.Scaffold, time.Now().UTC().UnixMilli())
	return err
}

func (s *Store) UpdateSkill(ctx context.Context, skill Skill) error {
	keywords, err := json.Marshal(skill.Keywords)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE skills SET name=?,description=?,keywords=?,instructions=?,scaffold=? WHERE id=?`,
		skill.Name, skill.Description, keywords, skill.Instructions, skill.Scaffold, skill.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) DeleteSkill(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM skills WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	return nil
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

func (s *Store) ThinkingDelta(t *Task, text string) error {
	t.Thinking += text
	return s.persist(t, Event{TaskID: t.ID, Type: "thinking", Text: text}, "", "")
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

// DeleteTasks removes tasks, their audit trails and prior events in one
// transaction, then publishes lightweight deletion events for live clients.
func (s *Store) DeleteTasks(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM audit WHERE task=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE task=?`, id); err != nil {
			return err
		}
		payload, err := json.Marshal(Event{TaskID: id, Type: "deleted"})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events(task,payload) VALUES(?,?)`, id, payload); err != nil {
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

type UsageRecord struct {
	TaskID           string
	At               time.Time
	ModelID          string
	ModelName        string
	Model            string
	Provider         string
	Local            bool
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Estimated        bool
}

type UsageSummary struct {
	PromptTokens      int64 `json:"promptTokens"`
	CompletionTokens  int64 `json:"completionTokens"`
	TotalTokens       int64 `json:"totalTokens"`
	Requests          int64 `json:"requests"`
	EstimatedRequests int64 `json:"estimatedRequests"`
}

type ModelUsage struct {
	ModelID          string `json:"modelId"`
	ModelName        string `json:"modelName"`
	Model            string `json:"model"`
	Provider         string `json:"provider"`
	Local            bool   `json:"local"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	TotalTokens      int64  `json:"totalTokens"`
	Requests         int64  `json:"requests"`
}

type DailyUsage struct {
	Date             string `json:"date"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	TotalTokens      int64  `json:"totalTokens"`
	Requests         int64  `json:"requests"`
}

type UsageModel struct {
	ModelID   string `json:"modelId"`
	ModelName string `json:"modelName"`
	Model     string `json:"model"`
	Provider  string `json:"provider"`
	Local     bool   `json:"local"`
}

type TokenStats struct {
	Summary UsageSummary `json:"summary"`
	ByModel []ModelUsage `json:"byModel"`
	Daily   []DailyUsage `json:"daily"`
	Models  []UsageModel `json:"models"`
}

type UsageQuery struct {
	FromMs          int64
	ToMs            int64
	ModelID         string
	TZOffsetMinutes int
}

func (s *Store) RecordUsage(ctx context.Context, r UsageRecord) error {
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	total := r.TotalTokens
	if sum := r.PromptTokens + r.CompletionTokens; sum > total {
		total = sum
	}
	localInt, estInt := 0, 0
	if r.Local {
		localInt = 1
	}
	if r.Estimated {
		estInt = 1
	}
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO token_usage(task_id,at_ms,model_id,model_name,model,provider,local,prompt_tokens,completion_tokens,total_tokens,estimated)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		r.TaskID, r.At.UTC().UnixMilli(), r.ModelID, r.ModelName, r.Model, r.Provider, localInt,
		r.PromptTokens, r.CompletionTokens, total, estInt,
	)
	return err
}

func (s *Store) TokenStats(ctx context.Context, q UsageQuery) (TokenStats, error) {
	stats := TokenStats{
		ByModel: []ModelUsage{},
		Daily:   []DailyUsage{},
		Models:  []UsageModel{},
	}
	tz := q.TZOffsetMinutes
	if tz < -840 || tz > 840 {
		tz = 0
	}
	tzShift := -time.Duration(tz) * time.Minute

	modelRows, err := s.DB.QueryContext(ctx,
		`SELECT model_id, model_name, model, provider, local FROM token_usage ORDER BY id DESC`)
	if err != nil {
		return stats, err
	}
	seenModel := map[string]bool{}
	for modelRows.Next() {
		var m UsageModel
		var localInt int
		if err := modelRows.Scan(&m.ModelID, &m.ModelName, &m.Model, &m.Provider, &localInt); err != nil {
			modelRows.Close()
			return stats, err
		}
		m.Local = localInt != 0
		key := m.ModelID
		if key == "" {
			key = m.Provider + ":" + m.Model
		}
		if !seenModel[key] {
			seenModel[key] = true
			stats.Models = append(stats.Models, m)
		}
	}
	if err := modelRows.Close(); err != nil {
		return stats, err
	}

	var conds []string
	var args []any
	if q.FromMs > 0 {
		conds = append(conds, "at_ms >= ?")
		args = append(args, q.FromMs)
	}
	if q.ToMs > 0 {
		conds = append(conds, "at_ms <= ?")
		args = append(args, q.ToMs)
	}
	if q.ModelID != "" {
		conds = append(conds, "model_id = ?")
		args = append(args, q.ModelID)
	}
	query := `SELECT at_ms, model_id, model_name, model, provider, local, prompt_tokens, completion_tokens, total_tokens, estimated FROM token_usage`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY at_ms ASC"

	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	byModel := map[string]*ModelUsage{}
	byDay := map[string]*DailyUsage{}
	for rows.Next() {
		var atMs int64
		var modelID, modelName, model, provider string
		var localInt, estInt int
		var prompt, completion, total int64
		if err := rows.Scan(&atMs, &modelID, &modelName, &model, &provider, &localInt, &prompt, &completion, &total, &estInt); err != nil {
			return stats, err
		}
		stats.Summary.PromptTokens += prompt
		stats.Summary.CompletionTokens += completion
		stats.Summary.TotalTokens += total
		stats.Summary.Requests++
		if estInt != 0 {
			stats.Summary.EstimatedRequests++
		}

		mKey := modelID
		if mKey == "" {
			mKey = provider + ":" + model
		}
		mu, ok := byModel[mKey]
		if !ok {
			mu = &ModelUsage{ModelID: modelID, ModelName: modelName, Model: model, Provider: provider, Local: localInt != 0}
			byModel[mKey] = mu
		}
		// Keep latest display name if model was renamed.
		if modelName != "" {
			mu.ModelName = modelName
		}
		mu.PromptTokens += prompt
		mu.CompletionTokens += completion
		mu.TotalTokens += total
		mu.Requests++

		day := time.UnixMilli(atMs).UTC().Add(tzShift).Format("2006-01-02")
		du, ok := byDay[day]
		if !ok {
			du = &DailyUsage{Date: day}
			byDay[day] = du
		}
		du.PromptTokens += prompt
		du.CompletionTokens += completion
		du.TotalTokens += total
		du.Requests++
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	for _, mu := range byModel {
		stats.ByModel = append(stats.ByModel, *mu)
	}
	slices.SortFunc(stats.ByModel, func(a, b ModelUsage) int {
		if a.TotalTokens != b.TotalTokens {
			if a.TotalTokens > b.TotalTokens {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ModelName, b.ModelName)
	})
	for _, du := range byDay {
		stats.Daily = append(stats.Daily, *du)
	}
	slices.SortFunc(stats.Daily, func(a, b DailyUsage) int {
		return strings.Compare(a.Date, b.Date)
	})
	return stats, nil
}

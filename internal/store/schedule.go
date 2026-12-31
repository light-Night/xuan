package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Schedule is a local, cron-like automation owned by one paired device. Its
// device identity and permission snapshot are re-validated before every run;
// the scheduler never bypasses the access manager.
type Schedule struct {
	ID          string    `json:"id"`
	DeviceID    string    `json:"deviceId"`
	Cron        string    `json:"cron"`
	Prompt      string    `json:"prompt"`
	Model       string    `json:"model"`
	LocalOnly   bool      `json:"localOnly"`
	Permissions []string  `json:"permissions"`
	Roots       []string  `json:"roots"`
	ProjectID   string    `json:"projectId,omitempty"`
	Unattended  bool      `json:"unattended"`
	Enabled     bool      `json:"enabled"`
	NextRunAt   time.Time `json:"nextRunAt"`
	LastRunAt   time.Time `json:"lastRunAt,omitempty"`
	LastTaskID  string    `json:"lastTaskId,omitempty"`
	// LastStatus is a fixed code (started/unavailable/busy/error/...); it never
	// carries paths, prompts or model output.
	LastStatus string    `json:"lastStatus,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

func timeFromMillis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func timeToMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMilli()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const scheduleColumns = `id,device_id,cron,prompt,model,local_only,permissions,roots,project_id,unattended,enabled,next_run_at,last_run_at,last_task_id,last_status,created_at`

func scanSchedule(scan func(dest ...any) error) (Schedule, error) {
	var sc Schedule
	var localOnly, unattended, enabled int
	var permissions, roots string
	var nextRun, lastRun, created int64
	if err := scan(&sc.ID, &sc.DeviceID, &sc.Cron, &sc.Prompt, &sc.Model, &localOnly, &permissions, &roots,
		&sc.ProjectID, &unattended, &enabled, &nextRun, &lastRun, &sc.LastTaskID, &sc.LastStatus, &created); err != nil {
		return Schedule{}, err
	}
	sc.LocalOnly = localOnly != 0
	sc.Unattended = unattended != 0
	sc.Enabled = enabled != 0
	sc.NextRunAt = timeFromMillis(nextRun)
	sc.LastRunAt = timeFromMillis(lastRun)
	sc.CreatedAt = timeFromMillis(created)
	if err := json.Unmarshal([]byte(permissions), &sc.Permissions); err != nil {
		return Schedule{}, err
	}
	if err := json.Unmarshal([]byte(roots), &sc.Roots); err != nil {
		return Schedule{}, err
	}
	return sc, nil
}

func (s *Store) CreateSchedule(ctx context.Context, sc Schedule) error {
	permissions, err := json.Marshal(sc.Permissions)
	if err != nil {
		return err
	}
	roots, err := json.Marshal(sc.Roots)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO schedules(`+scheduleColumns+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sc.ID, sc.DeviceID, sc.Cron, sc.Prompt, sc.Model, boolToInt(sc.LocalOnly), string(permissions), string(roots),
		sc.ProjectID, boolToInt(sc.Unattended), boolToInt(sc.Enabled), timeToMillis(sc.NextRunAt), timeToMillis(sc.LastRunAt),
		sc.LastTaskID, sc.LastStatus, timeToMillis(sc.CreatedAt))
	return err
}

// UpdateSchedule replaces the editable fields. Device identity, the last run
// record and creation time are preserved.
func (s *Store) UpdateSchedule(ctx context.Context, sc Schedule) error {
	permissions, err := json.Marshal(sc.Permissions)
	if err != nil {
		return err
	}
	roots, err := json.Marshal(sc.Roots)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE schedules SET
		cron=?,prompt=?,model=?,local_only=?,permissions=?,roots=?,project_id=?,unattended=?,enabled=?,next_run_at=?
		WHERE id=?`,
		sc.Cron, sc.Prompt, sc.Model, boolToInt(sc.LocalOnly), string(permissions), string(roots),
		sc.ProjectID, boolToInt(sc.Unattended), boolToInt(sc.Enabled), timeToMillis(sc.NextRunAt), sc.ID)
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

// UpdateScheduleRun advances the next fire time and records the outcome of the
// attempt that just ran.
func (s *Store) UpdateScheduleRun(ctx context.Context, id string, next, lastRun time.Time, taskID, status string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE schedules SET
		next_run_at=?,last_run_at=?,last_task_id=?,last_status=? WHERE id=?`,
		timeToMillis(next), timeToMillis(lastRun), taskID, status, id)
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

func (s *Store) Schedule(ctx context.Context, id string) (Schedule, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT `+scheduleColumns+` FROM schedules WHERE id=?`, id)
	return scanSchedule(row.Scan)
}

func (s *Store) Schedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+scheduleColumns+` FROM schedules ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// DueSchedules returns enabled schedules whose next fire time has arrived.
func (s *Store) DueSchedules(ctx context.Context, now time.Time) ([]Schedule, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+scheduleColumns+` FROM schedules WHERE enabled=1 AND next_run_at>0 AND next_run_at<=? ORDER BY next_run_at`,
		timeToMillis(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM schedules WHERE id=?`, id)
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

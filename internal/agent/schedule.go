package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"xuan/internal/access"
	"xuan/internal/store"
)

// schedulerInterval is how often the local scheduler looks for due runs.
const schedulerInterval = 30 * time.Second

// maxSchedulePrompt bounds the stored instruction so a plan stays reviewable.
const maxSchedulePrompt = 4096

// schedulePermissions lists every task-level permission a schedule may request.
// They mirror the permissions accepted by POST /api/tasks.
var schedulePermissions = []string{"read", "write", "network", "command", "mcp", "cloud", "memory"}

// unattendedPermissions is the maximum grant an unattended run may hold. Such a
// run must be able to finish with nobody present to approve an operation.
var unattendedPermissions = []string{"read", "memory"}

// ScheduleSpec is the browser-supplied payload for a scheduled task.
type ScheduleSpec struct {
	Cron        string   `json:"cron"`
	Prompt      string   `json:"prompt"`
	Model       string   `json:"model"`
	LocalOnly   bool     `json:"localOnly"`
	Permissions []string `json:"permissions"`
	Roots       []string `json:"roots"`
	ProjectID   string   `json:"projectId"`
	Unattended  bool     `json:"unattended"`
	Enabled     *bool    `json:"enabled,omitempty"`
}

func nextRun(expr string, after time.Time) (time.Time, bool) {
	schedule, err := parseCron(expr)
	if err != nil {
		return time.Time{}, false
	}
	return schedule.Next(after)
}

// scheduleStatus maps a launch error onto a fixed code. It never reflects the
// underlying message, so no path or model output can reach the schedule record.
func scheduleStatus(err error) string {
	switch {
	case err == nil:
		return "started"
	case errors.Is(err, ErrDenied):
		return "unavailable"
	case errors.Is(err, ErrState):
		return "busy"
	default:
		return "error"
	}
}

// normalizeSchedule validates and canonicalizes a browser payload. The owning
// device must already hold every requested permission.
func (c *Controller) normalizeSchedule(ctx context.Context, d access.Device, in ScheduleSpec) (store.Schedule, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || len(prompt) > maxSchedulePrompt || len(in.Roots) > 128 {
		return store.Schedule{}, ErrInvalid
	}
	// Parse now so a bad expression never reaches the scheduler loop.
	if !ValidCron(in.Cron) {
		return store.Schedule{}, ErrInvalid
	}
	permissions := make([]string, 0, len(in.Permissions))
	for _, name := range in.Permissions {
		if !slices.Contains(schedulePermissions, name) || slices.Contains(permissions, name) {
			return store.Schedule{}, ErrInvalid
		}
		if !d.Has(name) {
			return store.Schedule{}, ErrDenied
		}
		permissions = append(permissions, name)
	}
	localOnly := in.LocalOnly
	if in.Unattended {
		// Unattended runs are pinned to local-only, approval-free work.
		localOnly = true
		for _, name := range permissions {
			if !slices.Contains(unattendedPermissions, name) {
				return store.Schedule{}, ErrInvalid
			}
		}
	}
	c.mu.Lock()
	closed := c.closing
	paths := maps.Clone(c.policy.paths)
	c.mu.Unlock()
	if closed {
		return store.Schedule{}, ErrState
	}
	roots := make([]string, 0, len(in.Roots))
	for _, id := range in.Roots {
		if paths[id] == "" || slices.Contains(roots, id) {
			return store.Schedule{}, ErrInvalid
		}
		roots = append(roots, id)
	}
	if in.ProjectID != "" {
		project, err := c.store.Project(ctx, in.ProjectID)
		if err != nil || !slices.Contains(roots, project.Root) {
			return store.Schedule{}, ErrInvalid
		}
	}
	return store.Schedule{
		Cron: strings.TrimSpace(in.Cron), Prompt: prompt, Model: strings.TrimSpace(in.Model),
		LocalOnly: localOnly, Permissions: permissions, Roots: roots,
		ProjectID: in.ProjectID, Unattended: in.Unattended,
	}, nil
}

// Schedules returns every stored schedule newest-first. Schedules are shared
// across the paired browsers of this single-user host.
func (c *Controller) Schedules(ctx context.Context, d access.Device) ([]store.Schedule, error) {
	if !d.Has("chat") {
		return nil, ErrDenied
	}
	return c.store.Schedules(ctx)
}

func (c *Controller) CreateSchedule(ctx context.Context, d access.Device, in ScheduleSpec) (store.Schedule, error) {
	if !d.Has("chat") {
		return store.Schedule{}, ErrDenied
	}
	sc, err := c.normalizeSchedule(ctx, d, in)
	if err != nil {
		return store.Schedule{}, err
	}
	sc.ID = rand.Text()
	sc.DeviceID = d.ID
	sc.CreatedAt = time.Now().UTC()
	sc.Enabled = in.Enabled == nil || *in.Enabled
	next, ok := nextRun(sc.Cron, time.Now())
	if !ok {
		return store.Schedule{}, ErrInvalid
	}
	sc.NextRunAt = next.UTC()
	if err := c.store.CreateSchedule(ctx, sc); err != nil {
		return store.Schedule{}, err
	}
	return sc, nil
}

func (c *Controller) UpdateSchedule(ctx context.Context, d access.Device, id string, in ScheduleSpec) (store.Schedule, error) {
	if !d.Has("chat") {
		return store.Schedule{}, ErrDenied
	}
	existing, err := c.store.Schedule(ctx, id)
	if err != nil {
		return store.Schedule{}, err
	}
	sc, err := c.normalizeSchedule(ctx, d, in)
	if err != nil {
		return store.Schedule{}, err
	}
	sc.ID, sc.DeviceID, sc.CreatedAt = id, existing.DeviceID, existing.CreatedAt
	sc.LastRunAt, sc.LastTaskID, sc.LastStatus = existing.LastRunAt, existing.LastTaskID, existing.LastStatus
	sc.Enabled = existing.Enabled
	if in.Enabled != nil {
		sc.Enabled = *in.Enabled
	}
	next, ok := nextRun(sc.Cron, time.Now())
	if !ok {
		return store.Schedule{}, ErrInvalid
	}
	sc.NextRunAt = next.UTC()
	if err := c.store.UpdateSchedule(ctx, sc); err != nil {
		return store.Schedule{}, err
	}
	return sc, nil
}

func (c *Controller) DeleteSchedule(ctx context.Context, d access.Device, id string) error {
	if !d.Has("chat") {
		return ErrDenied
	}
	return c.store.DeleteSchedule(ctx, id)
}

// RunSchedule launches a stored schedule immediately under the requesting
// device, so an explicit action never exceeds the caller's current grants.
func (c *Controller) RunSchedule(ctx context.Context, d access.Device, id string) (store.Task, error) {
	if !d.Has("chat") {
		return store.Task{}, ErrDenied
	}
	sc, err := c.store.Schedule(ctx, id)
	if err != nil {
		return store.Task{}, err
	}
	t, err := c.startScheduleTask(ctx, d, sc)
	if err != nil {
		return store.Task{}, err
	}
	next, ok := nextRun(sc.Cron, time.Now())
	if !ok {
		next = time.Time{}
	}
	if err := c.store.UpdateScheduleRun(ctx, sc.ID, next, time.Now(), t.ID, "started"); err != nil {
		log.Print("could not record schedule run")
	}
	return t, nil
}

// startScheduleTask creates and launches the task for a schedule. The device
// must still hold every permission the schedule requests.
func (c *Controller) startScheduleTask(ctx context.Context, d access.Device, sc store.Schedule) (store.Task, error) {
	for _, name := range sc.Permissions {
		if !d.Has(name) {
			return store.Task{}, ErrDenied
		}
	}
	return c.Start(ctx, d, Spec{
		Prompt: sc.Prompt, Model: sc.Model, LocalOnly: sc.LocalOnly,
		Permissions: sc.Permissions, Roots: sc.Roots, ProjectID: sc.ProjectID,
		// A schedule that holds the memory grant may use confirmed memories.
		UseMemory: slices.Contains(sc.Permissions, "memory"),
		AutoRun:   true,
	})
}

// StartScheduler runs the local scheduler until Close. Wire it after Check.
func (c *Controller) StartScheduler() {
	c.mu.Lock()
	if c.closing || c.schedCancel != nil {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.schedCancel = cancel
	c.wg.Add(1)
	c.mu.Unlock()
	go func() {
		defer c.wg.Done()
		c.schedulerLoop(ctx)
	}()
}

func (c *Controller) schedulerLoop(ctx context.Context) {
	// A restart recomputes each enabled schedule's next fire time, so a window
	// missed while the daemon was down is skipped rather than replayed.
	c.resyncSchedules(ctx)
	ticker := time.NewTicker(schedulerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			c.runDueSchedules(ctx, now)
		}
	}
}

func (c *Controller) resyncSchedules(ctx context.Context) {
	list, err := c.store.Schedules(ctx)
	if err != nil {
		log.Print("could not list schedules")
		return
	}
	now := time.Now()
	for _, sc := range list {
		if !sc.Enabled {
			continue
		}
		next, ok := nextRun(sc.Cron, now)
		if !ok {
			continue
		}
		if err := c.store.UpdateScheduleRun(ctx, sc.ID, next, sc.LastRunAt, sc.LastTaskID, sc.LastStatus); err != nil {
			log.Print("could not resync schedule")
		}
	}
}

func (c *Controller) runDueSchedules(ctx context.Context, now time.Time) {
	due, err := c.store.DueSchedules(ctx, now)
	if err != nil {
		log.Print("could not read due schedules")
		return
	}
	for _, sc := range due {
		c.fireSchedule(ctx, sc, now)
	}
}

func (c *Controller) fireSchedule(ctx context.Context, sc store.Schedule, now time.Time) {
	next, ok := nextRun(sc.Cron, now)
	if !ok {
		// An expression that can no longer match is parked, never looped.
		_ = c.store.UpdateScheduleRun(ctx, sc.ID, time.Time{}, now, "", "error")
		return
	}
	var taskID, status string
	d, err := c.Check(ctx, sc.DeviceID)
	if err != nil {
		status = "unavailable"
	} else if t, launchErr := c.startScheduleTask(ctx, d, sc); launchErr != nil {
		status = scheduleStatus(launchErr)
	} else {
		taskID, status = t.ID, "started"
	}
	if err := c.store.UpdateScheduleRun(ctx, sc.ID, next, now, taskID, status); err != nil {
		log.Print("could not record schedule run")
	}
}

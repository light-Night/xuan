package agent

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"xuan/internal/access"
)

// configuredController adds one writable root so schedules can reference it.
func configuredController(t *testing.T) (*Controller, access.Device) {
	t.Helper()
	c, d := controller(t)
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Path: t.TempDir(), Writable: true}}
	if err := c.Configure(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	return c, d
}

func TestScheduleCRUDValidatesInput(t *testing.T) {
	c, d := configuredController(t)
	ctx := t.Context()
	if list, err := c.Schedules(ctx, d); err != nil || len(list) != 0 {
		t.Fatalf("initial list = %v, %v", list, err)
	}

	sc, err := c.CreateSchedule(ctx, d, ScheduleSpec{
		Cron: "@daily", Prompt: "  总结今天  ", Permissions: []string{"read"}, Roots: []string{"notes"},
	})
	if err != nil || sc.ID == "" || sc.DeviceID != d.ID || !sc.Enabled {
		t.Fatalf("create = %+v, %v", sc, err)
	}
	if sc.Prompt != "总结今天" || sc.NextRunAt.IsZero() || !sc.NextRunAt.After(time.Now()) {
		t.Fatalf("not normalized: %+v", sc)
	}
	if list, err := c.Schedules(ctx, d); err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}

	for _, bad := range []ScheduleSpec{
		{Cron: "not a cron", Prompt: "x"},
		{Cron: "@daily", Prompt: "   "},
		{Cron: "@daily", Prompt: "x", Permissions: []string{"unknown"}},
		{Cron: "@daily", Prompt: "x", Permissions: []string{"read", "read"}},
		{Cron: "@daily", Prompt: "x", Roots: []string{"missing"}},
	} {
		if _, err := c.CreateSchedule(ctx, d, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid schedule %+v: %v", bad, err)
		}
	}
	// A schedule may never request a grant its owner does not hold.
	if _, err := c.CreateSchedule(ctx, d, ScheduleSpec{Cron: "@daily", Prompt: "x", Permissions: []string{"command"}}); !errors.Is(err, ErrDenied) {
		t.Fatalf("accepted a permission the device does not hold: %v", err)
	}

	updated, err := c.UpdateSchedule(ctx, d, sc.ID, ScheduleSpec{
		Cron: "0 9 * * *", Prompt: "新的内容", Permissions: []string{"read", "memory"},
	})
	// Creation time survives an edit; the store keeps millisecond precision.
	if err != nil || updated.ID != sc.ID || updated.Cron != "0 9 * * *" || !updated.Enabled ||
		!updated.CreatedAt.Equal(sc.CreatedAt.Truncate(time.Millisecond)) {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	off := false
	if disabled, err := c.UpdateSchedule(ctx, d, sc.ID, ScheduleSpec{Cron: "@daily", Prompt: "x", Enabled: &off}); err != nil || disabled.Enabled {
		t.Fatalf("disable = %+v, %v", disabled, err)
	}
	if _, err := c.UpdateSchedule(ctx, d, "missing", ScheduleSpec{Cron: "@daily", Prompt: "x"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("update missing = %v", err)
	}

	if err := c.DeleteSchedule(ctx, d, sc.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteSchedule(ctx, d, sc.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("double delete = %v", err)
	}
}

func TestUnattendedPinsLocalOnlyAndLimitsPermissions(t *testing.T) {
	c, d := configuredController(t)
	ctx := t.Context()

	sc, err := c.CreateSchedule(ctx, d, ScheduleSpec{
		Cron: "@daily", Prompt: "x", LocalOnly: false, Unattended: true, Permissions: []string{"read"},
	})
	if err != nil || !sc.Unattended || !sc.LocalOnly {
		t.Fatalf("unattended = %+v, %v", sc, err)
	}
	// An unattended run has nobody to approve a write, so it is rejected outright.
	if _, err := c.CreateSchedule(ctx, d, ScheduleSpec{Cron: "@daily", Prompt: "x", Unattended: true, Permissions: []string{"write"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unattended write = %v", err)
	}
}

func TestScheduleAPIsRequireChatPermission(t *testing.T) {
	c, _ := configuredController(t)
	ctx := t.Context()
	limited := access.Device{ID: "reader", Permissions: []string{"read"}}

	if _, err := c.Schedules(ctx, limited); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device listed schedules")
	}
	if _, err := c.CreateSchedule(ctx, limited, ScheduleSpec{Cron: "@daily", Prompt: "x", Permissions: []string{"read"}}); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device created a schedule")
	}
	if err := c.DeleteSchedule(ctx, limited, "s1"); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device deleted a schedule")
	}
}

func TestRunScheduleNeverExceedsTheDeviceGrants(t *testing.T) {
	c, d := configuredController(t)
	ctx := t.Context()
	sc, err := c.CreateSchedule(ctx, d, ScheduleSpec{Cron: "@daily", Prompt: "x", Permissions: []string{"read", "memory"}})
	if err != nil {
		t.Fatal(err)
	}
	// The device lost the memory grant after the schedule was stored.
	weak := access.Device{ID: d.ID, Permissions: []string{"chat", "read"}}
	if _, err := c.RunSchedule(ctx, weak, sc.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("run exceeded grants: %v", err)
	}
}

func TestSchedulerSkipsMissedWindowsAndParksRevokedRuns(t *testing.T) {
	c, d := configuredController(t)
	ctx := t.Context()
	sc, err := c.CreateSchedule(ctx, d, ScheduleSpec{Cron: "@daily", Prompt: "x", Permissions: []string{"read"}})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate the daemon being down across the window: the past next-run is
	// recomputed forward rather than replayed.
	if err := c.store.UpdateScheduleRun(ctx, sc.ID, time.Now().Add(-time.Hour), time.Time{}, "", ""); err != nil {
		t.Fatal(err)
	}
	c.resyncSchedules(ctx)
	resynced, err := c.store.Schedule(ctx, sc.ID)
	if err != nil || !resynced.NextRunAt.After(time.Now()) {
		t.Fatalf("missed window was not skipped: %+v, %v", resynced, err)
	}

	// A revoked device parks the run without launching a task.
	c.Check = func(context.Context, string) (access.Device, error) { return access.Device{}, ErrDenied }
	now := time.Now()
	c.fireSchedule(ctx, resynced, now)
	fired, err := c.store.Schedule(ctx, sc.ID)
	if err != nil || fired.LastStatus != "unavailable" || fired.LastTaskID != "" || !fired.NextRunAt.After(now) {
		t.Fatalf("fire = %+v, %v", fired, err)
	}
}

func TestScheduleStatusStaysBounded(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "started"},
		{ErrDenied, "unavailable"},
		{ErrState, "busy"},
		{ErrInvalid, "error"},
	} {
		if got := scheduleStatus(tc.err); got != tc.want {
			t.Errorf("scheduleStatus(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestScheduleCRUDAndDue(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	ctx := t.Context()
	sc := Schedule{
		ID: "s1", DeviceID: "d", Cron: "@daily", Prompt: "p", Model: "local",
		LocalOnly: true, Permissions: []string{"read", "memory"}, Roots: []string{"notes"},
		Unattended: true, Enabled: true, NextRunAt: time.Now().Add(time.Hour), CreatedAt: time.Now(),
	}
	if err := s.CreateSchedule(ctx, sc); err != nil {
		t.Fatal(err)
	}
	got, err := s.Schedule(ctx, "s1")
	if err != nil || got.Cron != "@daily" || !got.Unattended || !got.LocalOnly ||
		len(got.Permissions) != 2 || len(got.Roots) != 1 || got.Prompt != "p" {
		t.Fatalf("roundtrip = %+v, %v", got, err)
	}
	if list, err := s.Schedules(ctx); err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}

	// Not due until its window arrives.
	if due, err := s.DueSchedules(ctx, time.Now()); err != nil || len(due) != 0 {
		t.Fatalf("due = %v, %v", due, err)
	}
	if err := s.UpdateScheduleRun(ctx, "s1", time.Now().Add(-time.Minute), time.Time{}, "", ""); err != nil {
		t.Fatal(err)
	}
	if due, err := s.DueSchedules(ctx, time.Now()); err != nil || len(due) != 1 || due[0].ID != "s1" {
		t.Fatalf("due = %v, %v", due, err)
	}

	got.Enabled, got.Prompt = false, "updated"
	if err := s.UpdateSchedule(ctx, got); err != nil {
		t.Fatal(err)
	}
	if after, err := s.Schedule(ctx, "s1"); err != nil || after.Prompt != "updated" || after.Enabled {
		t.Fatalf("update = %+v, %v", after, err)
	}
	// A disabled schedule is never due, even with a past window.
	if due, err := s.DueSchedules(ctx, time.Now()); err != nil || len(due) != 0 {
		t.Fatalf("disabled due = %v, %v", due, err)
	}

	if err := s.UpdateSchedule(ctx, Schedule{ID: "missing"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("update missing = %v", err)
	}
	if err := s.DeleteSchedule(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSchedule(ctx, "s1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("double delete = %v", err)
	}
}

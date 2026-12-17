package store

import (
	"path/filepath"
	"testing"
)

func TestReplayAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xuan.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	task := Task{ID: "t", Status: "running", Prompt: "private prompt"}
	if err := s.Save(&task, "running", "start"); err != nil {
		t.Fatal(err)
	}
	list, seq, err := s.List(ctx)
	if err != nil || len(list) != 1 || seq != 1 {
		t.Fatal(seq, list, err)
	}
	events, wake, err := s.Events(ctx, seq)
	if err != nil || len(events) != 0 {
		t.Fatal(events, err)
	}
	if err := s.Delta(&task, "private answer"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("lost update")
	}
	task.Status = "waiting"
	task.Approval = &Approval{ID: "must-not-survive", Detail: "private diff"}
	if err := s.Save(&task, "waiting", "write"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	events, _, err = s.Events(ctx, seq)
	if err != nil || len(events) != 3 || events[0].Text != "private answer" || events[1].Task.Approval != nil ||
		events[2].Task.Status != "interrupted" || events[2].Task.Answer != "private answer" {
		t.Fatal(events, err)
	}
	audit, err := s.Audit(ctx, task.ID)
	if err != nil || len(audit) != 3 || audit[1].Seq != 3 || audit[1].Summary != "write" || audit[2].Type != "interrupted" {
		t.Fatal(audit, err)
	}
}

func TestFailedAuditRollsBackEntireChange(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	if _, err := s.DB.Exec("DROP TABLE audit"); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(&Task{ID: "t"}, "running", "start"); err == nil {
		t.Fatal("expected error")
	}
	tasks, seq, err := s.List(t.Context())
	if err != nil || seq != 0 || len(tasks) != 0 {
		t.Fatal(seq, tasks, err)
	}
}

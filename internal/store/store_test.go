package store

import (
	"path/filepath"
	"testing"
	"time"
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

func TestTokenUsageStatsAndDateRange(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	ctx := t.Context()

	day1 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC) // 2026-12-21 02:00 UTC+8
	for _, rec := range []UsageRecord{
		{TaskID: "t1", At: day1, ModelID: "m1", ModelName: "本地", Model: "qwen3", Provider: "ollama", Local: true, PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150},
		{TaskID: "t2", At: day2, ModelID: "m1", ModelName: "本地新名", Model: "qwen3", Provider: "ollama", Local: true, PromptTokens: 200, CompletionTokens: 80, TotalTokens: 280},
		{TaskID: "t3", At: day2, ModelID: "m2", ModelName: "云端", Model: "gpt-4.1", Provider: "openai", Local: false, PromptTokens: 500, CompletionTokens: 120, TotalTokens: 620, Estimated: true},
	} {
		if err := s.RecordUsage(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}

	all, err := s.TokenStats(ctx, UsageQuery{TZOffsetMinutes: -480})
	if err != nil {
		t.Fatal(err)
	}
	if all.Summary.TotalTokens != 1050 || all.Summary.PromptTokens != 800 || all.Summary.CompletionTokens != 250 ||
		all.Summary.Requests != 3 || all.Summary.EstimatedRequests != 1 {
		t.Fatalf("unexpected summary: %+v", all.Summary)
	}
	if len(all.ByModel) != 2 || all.ByModel[0].ModelID != "m2" || all.ByModel[1].ModelID != "m1" || all.ByModel[1].ModelName != "本地新名" {
		t.Fatalf("unexpected byModel: %+v", all.ByModel)
	}
	if len(all.Daily) != 2 || all.Daily[0].Date != "2026-12-19" || all.Daily[1].Date != "2026-12-21" || all.Daily[1].TotalTokens != 900 {
		t.Fatalf("unexpected daily (UTC+8): %+v", all.Daily)
	}

	filtered, err := s.TokenStats(ctx, UsageQuery{
		FromMs:          day2.UnixMilli(),
		ToMs:            day2.UnixMilli(),
		ModelID:         "m1",
		TZOffsetMinutes: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Summary.TotalTokens != 280 || filtered.Summary.Requests != 1 || len(filtered.Models) != 2 {
		t.Fatalf("unexpected filtered stats: %+v", filtered)
	}
}

func TestDeleteTasksEmitsDeletedEvents(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	ctx := t.Context()

	t1 := Task{ID: "t1", Status: "completed", Prompt: "hello"}
	t2 := Task{ID: "t2", ParentID: "t1", Status: "completed", Prompt: "follow"}
	if err := s.Save(&t1, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(&t2, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUsage(ctx, UsageRecord{TaskID: "t1", ModelID: "m1", Model: "qwen", Provider: "ollama", Local: true, PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}); err != nil {
		t.Fatal(err)
	}
	_, cursor, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTasks(ctx, []string{"t1", "t2"}); err != nil {
		t.Fatal(err)
	}
	list, _, err := s.List(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("expected 0 tasks after delete, got %+v %v", list, err)
	}
	events, _, err := s.Events(ctx, cursor)
	if err != nil || len(events) != 2 || events[0].Type != "deleted" || events[1].Type != "deleted" {
		t.Fatalf("expected 2 deleted events, got %+v %v", events, err)
	}
	audit, err := s.Audit(ctx, "t1")
	if err != nil || len(audit) != 0 {
		t.Fatalf("expected audit cleaned up, got %+v %v", audit, err)
	}
	stats, err := s.TokenStats(ctx, UsageQuery{})
	if err != nil || stats.Summary.TotalTokens != 15 {
		t.Fatalf("expected token usage preserved after deleting conversation, got %+v %v", stats, err)
	}
}

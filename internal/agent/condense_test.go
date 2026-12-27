package agent

import (
	"fmt"
	"strings"
	"testing"

	"xuan/internal/providers"
	"xuan/internal/store"
)

const notesFrame = `{"done":true,"message":{"content":"NOTES"}}`

// isCondense tells a request for notes from an ordinary one.
func isCondense(body string) bool { return strings.Contains(body, "You condense a conversation") }

func condensing(t *testing.T, setup func(*Controller, string)) (*Controller, func(Spec) store.Task, *[]string) {
	t.Helper()
	var bodies *[]string
	c, d, first, bodies := scripted(t, setup, func(n int) string {
		if n > 1 && isCondense((*bodies)[n-1]) {
			return notesFrame
		}
		return answerFrame
	})
	waitStatus(t, c, d, first.ID, "completed")
	return c, func(s Spec) store.Task {
		t.Helper()
		s.LocalOnly, s.AutoRun = true, true
		s.Permissions, s.Roots = []string{"read", "write"}, []string{"notes"}
		task, err := c.Start(t.Context(), d, s)
		if err != nil {
			t.Fatal(err)
		}
		return waitStatus(t, c, d, task.ID, "completed")
	}, bodies
}

func firstTask(t *testing.T, c *Controller) store.Task {
	t.Helper()
	tasks, _, err := c.store.List(t.Context())
	if err != nil || len(tasks) != 1 {
		t.Fatal(tasks, err)
	}
	return tasks[0]
}

func TestCompactTurnReplacesEarlierHistory(t *testing.T) {
	c, run, bodies := condensing(t, nil)
	second := run(Spec{Prompt: "SECRET-DETAIL", ParentID: firstTask(t, c).ID})
	compact := run(Spec{Prompt: "压缩上下文", ParentID: second.ID, Compact: true})
	if compact.Summary != "NOTES" || compact.Answer != "NOTES" || !strings.Contains((*bodies)[2], "SECRET-DETAIL") {
		t.Fatalf("%+v", compact)
	}
	run(Spec{Prompt: "next", ParentID: compact.ID})
	last := (*bodies)[len(*bodies)-1]
	if len(*bodies) != 4 || !strings.Contains(last, "NOTES") || strings.Contains(last, "SECRET-DETAIL") {
		t.Fatal(len(*bodies), last)
	}
	// Nothing new to condense: reuse the notes without asking the model.
	if again := run(Spec{Prompt: "压缩上下文", ParentID: compact.ID, Compact: true}); again.Summary != "NOTES" || len(*bodies) != 4 {
		t.Fatal(again.Summary, len(*bodies))
	}
}

func TestNewConversationCarriesNotes(t *testing.T) {
	c, run, bodies := condensing(t, nil)
	first := firstTask(t, c)
	fresh := run(Spec{Prompt: "continue", CarryFrom: first.ID})
	if fresh.ParentID != "" || fresh.Summary != "NOTES" || fresh.Answer != "finished" || len(*bodies) != 3 || !strings.Contains((*bodies)[2], "NOTES") {
		t.Fatalf("%d %+v", len(*bodies), fresh)
	}
	run(Spec{Prompt: "follow up", ParentID: fresh.ID})
	if len(*bodies) != 4 || !strings.Contains((*bodies)[3], "NOTES") {
		t.Fatal("follow-up lost the notes")
	}
}

func TestCarryNeedsTheGrantsOfItsSource(t *testing.T) {
	c, d, first, _ := scripted(t, nil, func(int) string { return answerFrame })
	waitStatus(t, c, d, first.ID, "completed")
	for _, spec := range []Spec{
		{Prompt: "x", LocalOnly: true, CarryFrom: first.ID},
		{Prompt: "x", LocalOnly: true, CarryFrom: "missing"},
		{Prompt: "x", LocalOnly: true, Compact: true},
		{Prompt: "x", LocalOnly: true, CarryFrom: first.ID, ParentID: first.ID},
	} {
		if _, err := c.Start(t.Context(), d, spec); err == nil {
			t.Errorf("accepted %+v", spec)
		}
	}
}

func TestLongHistoryCondensesAutomatically(t *testing.T) {
	c, run, bodies := condensing(t, func(c *Controller, _ string) {
		cfg := c.Config()
		cfg.Models[0].Capabilities = providers.Capabilities{Streaming: true, Cancellation: true, Tools: true, ContextTokens: 5000}
		if err := c.Configure(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
	})
	prev := firstTask(t, c)
	for i := range 2 {
		prev = run(Spec{Prompt: fmt.Sprint(i, strings.Repeat("长", 1200)), ParentID: prev.ID})
	}
	last := (*bodies)[len(*bodies)-1]
	if prev.Summary != "" || strings.Contains(last, "NOTES") {
		t.Fatal("condensed too early")
	}
	prev = run(Spec{Prompt: "end" + strings.Repeat("长", 1200), ParentID: prev.ID})
	last = (*bodies)[len(*bodies)-1]
	if prev.Summary != "NOTES" || !strings.Contains(last, "NOTES") || strings.Contains(last, "0长") {
		t.Fatal("long history was not condensed")
	}
}

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xuan/internal/access"
	"xuan/internal/knowledge"
	"xuan/internal/providers"
	"xuan/internal/store"
)

func controller(t *testing.T) (*Controller, access.Device) {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.DB.Close() })
	k, err := knowledge.New(db.DB)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(db, k, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := access.Device{ID: "owner", Permissions: []string{"chat", "read", "write", "memory", "cloud", "network"}}
	c.Check = func(ctx context.Context, id string) (access.Device, error) {
		if id != d.ID {
			return access.Device{}, ErrDenied
		}
		return d, ctx.Err()
	}
	t.Cleanup(c.Close)
	return c, d
}

func TestMissingDirectoryDoesNotBlockLocalRecovery(t *testing.T) {
	c, d := controller(t)
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "state", Path: c.dir}}
	if err := c.Configure(t.Context(), cfg); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted daemon state as document root", err)
	}
	path := t.TempDir()
	cfg.Roots = []Root{{ID: "drive", Path: path}}
	if err := c.Configure(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	restored, err := New(c.store, c.Knowledge, c.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if len(restored.Config().Roots) != 0 || len(restored.SavedConfig().Roots) != 1 {
		t.Fatal("unavailable directory must stay editable, not active")
	}
	if _, err := restored.Plan(t.Context(), d, Spec{Prompt: "search", Permissions: []string{"read"}, Roots: []string{"drive"}}); !errors.Is(err, ErrInvalid) {
		t.Fatal("missing directory still available", err)
	}
	cfg.Roots = []Root{}
	if err := restored.Configure(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
}

func waitStatus(t *testing.T, c *Controller, d access.Device, id, status string) store.Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var after int64
	for {
		events, wake, err := c.store.Events(ctx, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			after = event.Seq
			if event.TaskID == id && event.Task != nil && event.Task.Status == status {
				c.AttachApproval(d, event.Task)
				return *event.Task
			}
		}
		if len(events) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			task, _ := c.store.Get(t.Context(), id)
			t.Fatalf("wanted %s, got %s: %s", status, task.Status, task.Error)
		case <-wake:
		}
	}
}

func TestPlanAndWriteRequireBoundApproval(t *testing.T) {
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), "edited step") {
			t.Error("missing user plan", err)
		}
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, `{"done":true,"message":{"tool_calls":[{"function":{"name":"write","arguments":{"root":"notes","path":"test.md","content":"private output"}}}]}}`+"\n")
		case 2:
			if !strings.Contains(string(body), `"role":"tool"`) {
				t.Error("missing tool response")
			}
			io.WriteString(w, `{"done":true,"message":{"content":"finished"}}`+"\n")
		default:
			t.Error("unexpected model request")
		}
	}))
	defer mock.Close()
	c, d := controller(t)
	ctx := t.Context()
	root := t.TempDir()
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Path: root, Writable: true}}
	cfg.Models = []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	task, err := c.Plan(ctx, d, Spec{Prompt: "private prompt", LocalOnly: true, Permissions: []string{"write"}, Roots: []string{"notes"}})
	if err != nil || task.Status != "planned" || calls.Load() != 0 {
		t.Fatal(task, err)
	}
	if err := c.Run(ctx, d, task.ID, []string{"edited step"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx, d, task.ID, nil); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
	waiting := waitStatus(t, c, d, task.ID, "waiting")
	if waiting.Approval == nil || !strings.Contains(waiting.Approval.Detail, "private output") {
		t.Fatal("missing write preview")
	}
	path := filepath.Join(root, "test.md")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("premature write")
	}
	other := d
	other.ID = "other"
	approval := waiting.Approval.ID
	if err := c.Decide(ctx, other, task.ID, approval, true); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if err := c.Decide(ctx, d, task.ID, approval, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Decide(ctx, d, task.ID, approval, true); !errors.Is(err, ErrState) {
		t.Fatal("reused approval")
	}
	done := waitStatus(t, c, d, task.ID, "completed")
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "private output" || done.Answer != "finished" || calls.Load() != 2 {
		t.Fatal("incorrect write", done.Answer, err)
	}
	events, err := c.store.Audit(ctx, task.ID)
	data, _ := json.Marshal(events)
	if err != nil || strings.Contains(string(data), "private") || !strings.Contains(string(data), "approved") {
		t.Fatal("incorrect audit", err)
	}
}

func TestCompletedTaskSuggestsMemories(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"done":true,"message":{"content":"好的。"}}`+"\n")
	}))
	defer mock.Close()
	c, d := controller(t)
	ctx := t.Context()
	cfg := c.Config()
	cfg.Models = []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	started, err := c.Start(ctx, d, Spec{Prompt: "请记住我习惯用中文回答。", LocalOnly: true, AutoRun: true})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, d, started.ID, "completed")
	// The suggestion is written after the final task state, so poll briefly.
	var candidates []knowledge.MemoryCandidate
	for range 100 {
		if candidates, err = c.Knowledge.ListCandidates(ctx); err != nil {
			t.Fatal(err)
		}
		if len(candidates) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(candidates) != 1 || candidates[0].Text != "请记住我习惯用中文回答" {
		t.Fatalf("candidates: %+v", candidates)
	}
	if memories, err := c.Knowledge.ListMemories(ctx); err != nil || len(memories) != 0 {
		t.Fatalf("suggestion was auto-confirmed: %+v %v", memories, err)
	}
}

func TestCloudHistoryRequiresConsentAndRevocationCancels(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	cfg := c.Config()
	cfg.Models = append(cfg.Models, providers.Endpoint{ID: "remote", Kind: providers.OpenAI, Model: "mock", BaseURL: "https://example.invalid/v1"})
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Plan(ctx, d, Spec{Prompt: "hello", Model: "remote", LocalOnly: true}); !errors.Is(err, providers.ErrLocalOnly) {
		t.Fatal("local mode accepted remote", err)
	}
	prev := store.Task{ID: "prev", DeviceID: d.ID, Prompt: "previous", Answer: "local answer", Status: "completed", UseMemory: true}
	if err := c.store.Save(&prev, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Prompt: "hello", Model: "remote", ParentID: prev.ID}
	if _, err := c.Plan(ctx, d, spec); !errors.Is(err, ErrDenied) {
		t.Fatal("downgraded memory scope")
	}
	spec.UseMemory = true
	task, err := c.Plan(ctx, d, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx, d, task.ID, nil); err != nil {
		t.Fatal(err)
	}
	waiting := waitStatus(t, c, d, task.ID, "waiting")
	a := waiting.Approval
	if a == nil || a.Kind != "cloud" || !strings.Contains(a.Summary, "example.invalid") || !strings.Contains(a.Detail, "local answer") {
		t.Fatal("missing scoped cloud approval", a)
	}
	c.Revoke(d.ID)
	if err := c.Decide(ctx, d, task.ID, a.ID, true); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
	waitStatus(t, c, d, task.ID, "stopped")
}

func TestStopCancelsModel(t *testing.T) {
	canceled := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"done":false,"message":{"content":"partial"}}`+"\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-time.After(5 * time.Second):
		}
	}))
	defer mock.Close()
	c, d := controller(t)
	cfg := c.Config()
	cfg.Models = []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL}}
	ctx := t.Context()
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	task, err := c.Plan(ctx, d, Spec{Prompt: "hello", LocalOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx, d, task.ID, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(4 * time.Second)
	for {
		_, wake, err := c.store.Events(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		row, err := c.store.Get(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Answer == "partial" {
			break
		}
		select {
		case <-wake:
		case <-deadline:
			t.Fatal("no delta")
		}
	}
	if err := c.Stop(ctx, d, task.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, d, task.ID, "stopped")
	select {
	case <-canceled:
	case <-deadline:
		t.Fatal("upstream model not canceled")
	}
}

func TestStartAutoRunPlansAndExecutesDirectly(t *testing.T) {
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, `{"done":true,"message":{"tool_calls":[{"function":{"name":"read","arguments":{"root":"notes","path":"doc.md"}}}]}}`+"\n")
		case 2:
			io.WriteString(w, `{"done":true,"message":{"content":"已阅读文档并整理完成。"}}`+"\n")
		default:
			t.Error("unexpected model request")
		}
	}))
	defer mock.Close()
	c, d := controller(t)
	ctx := t.Context()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "doc.md"), []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Path: root}}
	cfg.Models = []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	// Default AutoRun=false stays in planned state for backward compatibility.
	planned, err := c.Start(ctx, d, Spec{Prompt: "compat", LocalOnly: true})
	if err != nil || planned.Status != "planned" || len(planned.Plan) < 2 {
		t.Fatalf("unexpected planned task: %+v %v", planned, err)
	}

	// AutoRun=true starts execution immediately without requiring Run().
	started, err := c.Start(ctx, d, Spec{
		Prompt: "read doc", LocalOnly: true, Permissions: []string{"read"}, Roots: []string{"notes"}, AutoRun: true,
	})
	if err != nil || started.Status != "running" {
		t.Fatalf("expected immediate running task, got %+v %v", started, err)
	}
	done := waitStatus(t, c, d, started.ID, "completed")
	if done.Answer != "已阅读文档并整理完成。" || calls.Load() != 2 {
		t.Fatalf("unexpected answer/calls: %q %d", done.Answer, calls.Load())
	}
	var sawRead bool
	for _, step := range done.Plan {
		if step.Status != "completed" {
			t.Fatalf("expected all plan steps completed, got %+v", done.Plan)
		}
		if step.Title == "读取文件内容" {
			sawRead = true
		}
	}
	if !sawRead {
		t.Fatalf("expected tool plan step recorded, got %+v", done.Plan)
	}
}

func TestLargeToolHistoryCompactsWithinContextBudget(t *testing.T) {
	var calls atomic.Int32
	var sawCompacted atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "earlier content compacted") {
			sawCompacted.Store(true)
		}
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, `{"done":true,"message":{"tool_calls":[{"function":{"name":"read","arguments":{"root":"notes","path":"large1.md"}}}]}}`+"\n")
		case 2:
			io.WriteString(w, `{"done":true,"message":{"tool_calls":[{"function":{"name":"read","arguments":{"root":"notes","path":"large2.md"}}}]}}`+"\n")
		case 3:
			io.WriteString(w, `{"done":true,"message":{"content":"已综合两份大文档完成整理。"}}`+"\n")
		default:
			t.Error("unexpected model request")
		}
	}))
	defer mock.Close()
	c, d := controller(t)
	ctx := t.Context()
	root := t.TempDir()
	chunk := strings.Repeat("这是一段较长的中文模板内容用于测试上下文自动压缩。", 120)
	if err := os.WriteFile(filepath.Join(root, "large1.md"), []byte(chunk), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "large2.md"), []byte(chunk), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Path: root}}
	cfg.Models = []providers.Endpoint{{
		ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL,
		Capabilities: providers.Capabilities{Streaming: true, Cancellation: true, Tools: true, ContextTokens: 3500},
	}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	started, err := c.Start(ctx, d, Spec{
		Prompt: "阅读两份大文档并总结", LocalOnly: true, Permissions: []string{"read"}, Roots: []string{"notes"}, AutoRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitStatus(t, c, d, started.ID, "completed")
	if done.Answer != "已综合两份大文档完成整理。" || calls.Load() != 3 || !sawCompacted.Load() {
		t.Fatalf("expected compacted completion, got answer=%q calls=%d compacted=%v", done.Answer, calls.Load(), sawCompacted.Load())
	}
}

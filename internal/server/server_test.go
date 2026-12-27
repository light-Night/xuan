package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"xuan/internal/access"
	"xuan/internal/agent"
	"xuan/internal/knowledge"
	"xuan/internal/store"
)

type streamRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (r *streamRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if strings.Contains(r.Body.String(), "public delta") {
		r.cancel()
	}
}

func TestSSECursorAndDeviceScope(t *testing.T) {
	const origin = "http://127.0.0.1:8787"
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.DB.Close()
	k, err := knowledge.New(db.DB)
	if err != nil {
		t.Fatal(err)
	}
	c, err := agent.New(db, k, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m, err := access.New(db.DB, access.Config{LocalOrigin: origin, OnRevoke: c.Revoke})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c.Check = m.Check
	app := Server{db, c, m}
	admin, public := app.Admin(), app.Public(fstest.MapFS{})
	var cookie *http.Cookie
	request := func(method, path string, in object, want int) object {
		t.Helper()
		body, _ := json.Marshal(in)
		req := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		if strings.HasPrefix(path, "/admin/") {
			ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, &net.UnixAddr{})
			admin.ServeHTTP(rec, req.WithContext(ctx))
		} else {
			req.RemoteAddr = "127.0.0.1:1234"
			req.Header.Set("Origin", origin)
			if cookie != nil {
				req.AddCookie(cookie)
			}
			public.ServeHTTP(rec, req)
		}
		if rec.Code != want {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if cookies := rec.Result().Cookies(); len(cookies) > 0 {
			cookie = cookies[0]
		}
		var out object
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	invite := request("POST", "/admin/invites", object{}, 200)
	pair := request("POST", "/api/pair/start", object{"name": "phone", "code": invite["code"]}, 200)
	request("POST", "/admin/confirm", object{"id": pair["id"], "allow": true, "permissions": []string{"chat"}}, 200)
	request("POST", "/api/pair/poll", object{"id": pair["id"]}, 200)
	session := request("GET", "/api/session", nil, 200)
	if session["csrf"] == "" || len(session["models"].([]any)) != 1 {
		t.Fatal("invalid session")
	}
	request("GET", "/api/memories", nil, 403)
	request("GET", "/api/search?q=query", nil, 403)

	hidden := store.Task{ID: "hidden", Permissions: []string{"read"}, Status: "running"}
	visible := store.Task{ID: "visible", Status: "running"}
	if err := db.Save(&visible, "running", "start"); err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&hidden, "running", "start"); err != nil {
		t.Fatal(err)
	}
	if err := db.Delta(&hidden, "private delta"); err != nil {
		t.Fatal(err)
	}
	if err := db.Delta(&visible, "public delta"); err != nil {
		t.Fatal(err)
	}
	request("GET", "/api/tasks/hidden", nil, 404)
	snapshot := request("GET", "/api/tasks", nil, 200)
	if len(snapshot["tasks"].([]any)) != 1 || snapshot["seq"] != float64(4) {
		t.Fatal(snapshot)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", origin+"/api/events?after=0", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Last-Event-ID", "2")
	req.AddCookie(cookie)
	rec := &streamRecorder{httptest.NewRecorder(), cancel}
	public.ServeHTTP(rec, req)
	if got := rec.Body.String(); !strings.HasPrefix(got, "id: 4\n") || !strings.Contains(got, "public delta") || strings.Contains(got, "private") {
		t.Fatal(got)
	}
}

func TestDeleteConversationsAndTokenStatsAPI(t *testing.T) {
	const origin = "http://127.0.0.1:8787"
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.DB.Close()
	k, err := knowledge.New(db.DB)
	if err != nil {
		t.Fatal(err)
	}
	c, err := agent.New(db, k, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m, err := access.New(db.DB, access.Config{LocalOrigin: origin, OnRevoke: c.Revoke})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c.Check = m.Check
	app := Server{db, c, m}
	admin, public := app.Admin(), app.Public(fstest.MapFS{})
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, in object, want int) object {
		t.Helper()
		var body []byte
		if in != nil {
			body, _ = json.Marshal(in)
		}
		req := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		if strings.HasPrefix(path, "/admin/") {
			ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, &net.UnixAddr{})
			admin.ServeHTTP(rec, req.WithContext(ctx))
		} else {
			req.RemoteAddr = "127.0.0.1:1234"
			req.Header.Set("Origin", origin)
			if csrf != "" && method != http.MethodGet {
				req.Header.Set("X-CSRF-Token", csrf)
			}
			if cookie != nil {
				req.AddCookie(cookie)
			}
			public.ServeHTTP(rec, req)
		}
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		if cookies := rec.Result().Cookies(); len(cookies) > 0 {
			cookie = cookies[0]
		}
		var out object
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	invite := request("POST", "/admin/invites", object{}, 200)
	pair := request("POST", "/api/pair/start", object{"name": "desktop", "code": invite["code"]}, 200)
	request("POST", "/admin/confirm", object{"id": pair["id"], "allow": true, "permissions": []string{"chat"}}, 200)
	request("POST", "/api/pair/poll", object{"id": pair["id"]}, 200)
	session := request("GET", "/api/session", nil, 200)
	csrf = session["csrf"].(string)

	models := session["models"].([]any)
	firstModel := models[0].(map[string]any)
	if firstModel["contextTokens"].(float64) <= 0 {
		t.Fatalf("expected contextTokens on session model: %+v", firstModel)
	}

	// Create a 2-turn completed thread, a running task, a hidden task, and another completed task.
	t1 := store.Task{ID: "t1", Status: "completed", Prompt: "turn 1"}
	t2 := store.Task{ID: "t2", ParentID: "t1", Status: "completed", Prompt: "turn 2"}
	t3 := store.Task{ID: "t3", Status: "completed", Prompt: "other chat"}
	running := store.Task{ID: "run1", Status: "running", Prompt: "active"}
	hidden := store.Task{ID: "hid1", Status: "completed", Permissions: []string{"read"}, Prompt: "secret"}
	for _, tk := range []*store.Task{&t1, &t2, &t3, &running, &hidden} {
		if err := db.Save(tk, tk.Status, "seed"); err != nil {
			t.Fatal(err)
		}
	}

	// Cannot delete hidden (404) or running (409) task.
	request("DELETE", "/api/tasks/hid1?thread=1", object{}, 404)
	request("DELETE", "/api/tasks/run1?thread=1", object{}, 409)

	// Delete the entire 2-turn thread via its latest turn ID.
	res := request("DELETE", "/api/tasks/t2?thread=1", object{}, 200)
	if len(res["deleted"].([]any)) != 2 {
		t.Fatalf("expected both turns deleted: %+v", res)
	}
	// Batch delete remaining completed task.
	batch := request("POST", "/api/tasks/delete", object{"ids": []string{"t3"}, "thread": true}, 200)
	if len(batch["deleted"].([]any)) != 1 {
		t.Fatalf("expected t3 deleted: %+v", batch)
	}
	list := request("GET", "/api/tasks", nil, 200)
	if len(list["tasks"].([]any)) != 1 {
		t.Fatalf("expected only running task remaining: %+v", list)
	}

	// Record token usage and verify /api/stats/tokens filtering.
	now := time.Now().UTC()
	if err := db.RecordUsage(t.Context(), store.UsageRecord{
		TaskID: "t1", At: now.Add(-48 * time.Hour), ModelID: "m-local", ModelName: "本地", Model: "qwen", Provider: "ollama", Local: true,
		PromptTokens: 100, CompletionTokens: 40, TotalTokens: 140,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUsage(t.Context(), store.UsageRecord{
		TaskID: "t2", At: now, ModelID: "m-cloud", ModelName: "云端", Model: "gpt-4.1", Provider: "openai", Local: false,
		PromptTokens: 300, CompletionTokens: 100, TotalTokens: 400,
	}); err != nil {
		t.Fatal(err)
	}

	allStats := request("GET", "/api/stats/tokens?tzOffset=-480", nil, 200)
	summary := allStats["summary"].(map[string]any)
	if summary["totalTokens"].(float64) != 540 || len(allStats["byModel"].([]any)) != 2 {
		t.Fatalf("unexpected allStats: %+v", allStats)
	}
	recentPath := "/api/stats/tokens?from=" + now.Add(-time.Hour).Format(time.RFC3339) + "&model=m-cloud"
	recentStats := request("GET", recentPath, nil, 200)
	recentSummary := recentStats["summary"].(map[string]any)
	if recentSummary["totalTokens"].(float64) != 400 || recentSummary["requests"].(float64) != 1 {
		t.Fatalf("unexpected recentStats: %+v", recentStats)
	}
	request("GET", "/api/stats/tokens?from=bad-date", nil, 400)
}

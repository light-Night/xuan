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

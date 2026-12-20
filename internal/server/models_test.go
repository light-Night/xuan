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

	"xuan/internal/access"
	"xuan/internal/agent"
	"xuan/internal/knowledge"
	"xuan/internal/store"
)

func TestModelSettingsRequirePairedDirectLocalBrowser(t *testing.T) {
	const local, remote = "http://127.0.0.1:8787", "https://xuan.invalid"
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
	m, err := access.New(db.DB, access.Config{LocalOrigin: local, Origin: remote})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c.Check = m.Check
	s := Server{Store: db, Agent: c, Access: m}
	admin, public := s.Admin(), s.Public(fstest.MapFS{})
	const secret = "just-a-test-value"
	var cookie *http.Cookie
	var csrf, forward string
	origin := local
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
			req.RemoteAddr = "127.0.0.1:1234" // relay and local browser use the same peer
			req.Header.Set("Origin", origin)
			if forward != "" {
				req.Header.Set(forward, "127.0.0.1")
			}
			if cookie != nil {
				req.AddCookie(cookie)
			}
			req.Header.Set("X-CSRF-Token", csrf)
			public.ServeHTTP(rec, req)
		}
		if rec.Code != want || strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("%s status %d, expected %d and no secrets", path, rec.Code, want)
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
	const path = "/api/settings/models"
	request("POST", "/admin/remote", object{"enabled": true}, 200)
	for _, origin = range []string{remote, local} {
		cookie, csrf = nil, ""
		request("GET", path, nil, 401)
		code := request("POST", "/admin/invites", object{}, 200)["code"]
		pair := request("POST", "/api/pair/start", object{"name": "browser", "code": code}, 200)
		grants := []string{"chat"}
		if origin == remote {
			grants = append(grants, "cloud", "read", "write")
		}
		request("POST", "/admin/confirm", object{"id": pair["id"], "allow": true, "permissions": grants}, 200)
		request("POST", "/api/pair/poll", object{"id": pair["id"]}, 200)
		session := request("GET", "/api/session", nil, 200)
		if session["manageModels"] != (origin == local) {
			t.Fatal("wrong trust boundary")
		}
		request("POST", path, object{}, 403)
		csrf = session["csrf"].(string)
		if origin == remote {
			request("GET", path, nil, 403)
			request("GET", "/api/settings/ollama", nil, 403)
			request("POST", path, object{}, 403)
		}
		for _, forward = range []string{"Forwarded", "X-Forwarded-For", "Via", "X-Real-IP"} {
			request("GET", path, nil, 403)
			request("POST", path, object{}, 403)
		}
		forward = ""
	}
	data := request("GET", path, nil, 200)
	if _, ok := data["roots"]; ok {
		t.Fatal("model settings returned admin configuration")
	}
	edit := object{"action": "save", "revision": data["revision"], "fields": object{
		"name": "local", "model": "test-mlx", "provider": "ollama", "url": "http://127.0.0.1:11434",
	}}
	edit["roots"] = []any{}
	request("POST", path, edit, 400)
	delete(edit, "roots")
	edit["key"] = secret
	request("POST", path, edit, 400)
	delete(edit, "key")
	saved := request("POST", path, edit, 200)
	if len(saved["models"].([]any)) != 2 || len(request("GET", "/admin/config", nil, 200)["models"].([]any)) != 2 {
		t.Fatal("model not visible to browser or Swift")
	}
	request("POST", path, edit, 409)
	request("POST", "/api/logout", object{}, 200)
	request("GET", path, nil, 401)
}

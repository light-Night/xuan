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

func TestSkillsAPI(t *testing.T) {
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
	pair := request("POST", "/api/pair/start", object{"name": "phone", "code": invite["code"]}, 200)
	request("POST", "/admin/confirm", object{"id": pair["id"], "allow": true, "permissions": []string{"chat"}}, 200)
	request("POST", "/api/pair/poll", object{"id": pair["id"]}, 200)
	session := request("GET", "/api/session", nil, 200)
	csrf = session["csrf"].(string)

	list := request("GET", "/api/skills", nil, 200)["skills"].([]any)
	if len(list) != 5 {
		t.Fatalf("expected 5 builtin skills, got %d", len(list))
	}
	if first := list[0].(map[string]any); first["builtin"] != true {
		t.Fatalf("builtins must be listed first: %+v", first)
	}

	created := request("POST", "/api/skills", object{
		"name": "竞品分析", "description": "对比竞品", "keywords": []string{"竞品"}, "instructions": "分析竞品",
	}, 200)
	id, _ := created["id"].(string)
	if id == "" || created["builtin"] == true {
		t.Fatalf("create returned %+v", created)
	}

	// Built-ins are read-only and invalid input is rejected.
	request("PUT", "/api/skills/doc-writer", object{"name": "覆盖", "instructions": "x"}, 403)
	request("DELETE", "/api/skills/doc-writer", object{}, 403)
	request("POST", "/api/skills", object{"name": "缺少指令", "instructions": ""}, 400)

	if updated := request("PUT", "/api/skills/"+id, object{"name": "竞品对比", "instructions": "对比分析"}, 200); updated["name"] != "竞品对比" {
		t.Fatalf("update returned %+v", updated)
	}
	request("DELETE", "/api/skills/"+id, object{}, 200)
	request("DELETE", "/api/skills/"+id, object{}, 404)
	if after := request("GET", "/api/skills", nil, 200)["skills"].([]any); len(after) != 5 {
		t.Fatalf("expected 5 skills after delete, got %d", len(after))
	}
}

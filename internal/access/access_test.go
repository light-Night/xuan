package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	local  = "http://127.0.0.1:8787"
	remote = "https://xuan.example.org"
)

type fixture struct {
	t       *testing.T
	m       *Manager
	db      *sql.DB
	revoked chan string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	f := &fixture{t: t, db: db, revoked: make(chan string, 8)}
	f.open(remote)
	return f
}

func (f *fixture) open(origin string) {
	f.t.Helper()
	m, err := New(f.db, Config{LocalOrigin: local, Origin: origin, OnRevoke: func(id string) {
		f.revoked <- id
	}})
	if err != nil {
		f.t.Fatal(err)
	}
	f.m = m
	f.t.Cleanup(m.Close)
}

func request(origin, path, body string) *http.Request {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:44000"
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	return r
}

func run(t *testing.T, handler http.Handler, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", r.Method, r.URL.Path, w.Code, want, w.Body)
	}
	return w
}

func result[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *fixture) admin(path, body string, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	r := request(local, "/admin/"+path, body)
	r.Header.Del("Origin")
	ctx := context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Net: "unix"})
	return run(f.t, f.m.Admin(nil), r.WithContext(ctx), want)
}

func sessionHandler(w http.ResponseWriter, r *http.Request) {
	d, _ := DeviceFrom(r.Context())
	reply(w, 200, map[string]any{"device": d, "csrf": CSRFFrom(r.Context())})
}

func (f *fixture) api(r *http.Request, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	return run(f.t, f.m.Public(http.HandlerFunc(sessionHandler)), r, want)
}

func (f *fixture) invite() string {
	return result[struct{ Code string }](f.t, f.admin("invites", `{}`, 200)).Code
}

func (f *fixture) start(origin string) string {
	f.t.Helper()
	body := fmt.Sprintf(`{"code":"%s","name":"我的手机"}`, f.invite())
	p := result[pairing](f.t, f.api(request(origin, "/api/pair/start", body), 200))
	f.api(request(origin, "/api/pair/start", body), 403)
	list := result[struct{ Pending []pairing }](f.t, f.admin("pending", "", 200))
	if len(list.Pending) != 1 || p.ID == "" || p.Phrase == "" || p.ID != list.Pending[0].ID ||
		p.Phrase != list.Pending[0].Phrase || list.Pending[0].Name != "我的手机" || !p.ExpiresAt.After(time.Now()) {
		f.t.Fatal("pairing mismatch")
	}
	f.poll(origin, p.ID, "pending")
	return p.ID
}

func (f *fixture) approve(id string) {
	f.t.Helper()
	f.admin("confirm", `{"id":"`+id+`","allow":true,"permissions":["chat","read"]}`, 200)
}

func (f *fixture) poll(origin, id, want string) *httptest.ResponseRecorder {
	f.t.Helper()
	w := f.api(request(origin, "/api/pair/poll", `{"id":"`+id+`"}`), 200)
	got := result[struct{ Status string }](f.t, w).Status
	if got != want || want != "approved" && w.Header().Get("Set-Cookie") != "" {
		f.t.Fatalf("pairing poll: got %q, want %q", got, want)
	}
	return w
}

type browser struct {
	Device Device
	CSRF   string
	cookie *http.Cookie
	origin string
}

func (b browser) req(path, body string) *http.Request {
	r := request(b.origin, path, body)
	r.AddCookie(b.cookie)
	r.Header.Set("X-CSRF-Token", b.CSRF)
	return r
}

func (f *fixture) pair(origin string) browser {
	f.t.Helper()
	id := f.start(origin)
	f.approve(id)
	cookies := f.poll(origin, id, "approved").Result().Cookies()
	f.poll(origin, id, "expired")
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Secure != (origin == remote) ||
		cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].Domain != "" ||
		origin == remote && !strings.HasPrefix(cookies[0].Name, "__Host-") {
		f.t.Fatal("unsafe cookie attributes")
	}
	r := request(origin, "/api/session", "")
	r.AddCookie(cookies[0])
	b := result[browser](f.t, f.api(r, 200))
	b.cookie, b.origin = cookies[0], origin
	if b.Device.ID == "" || !b.Device.Has("read") || b.Device.Has("write") || b.CSRF == "" || b.CSRF == b.cookie.Value {
		f.t.Fatal("unexpected session")
	}
	return b
}

func TestPairingLimitsAndConfirmation(t *testing.T) {
	f := setup(t)
	f.api(request(local, "/api/session", ""), 401)
	code := f.invite()
	for range maxAttempts {
		f.api(request(local, "/api/pair/start", `{"code":"bad","name":"phone"}`), 403)
	}
	f.api(request(local, "/api/pair/start", `{"code":"`+code+`","name":"phone"}`), 403)
	code = f.invite()
	f.m.invite.expires = time.Now().Add(-time.Second)
	f.api(request(local, "/api/pair/start", `{"code":"`+code+`","name":"phone"}`), 403)
	id := f.start(local)
	for _, perms := range []string{`[]`, `["chat","admin"]`, `["read"]`, `["chat","chat"]`} {
		f.admin("confirm", `{"id":"`+id+`","allow":true,"permissions":`+perms+`}`, 400)
	}
	f.admin("confirm", `{"id":"`+id+`","allow":false}`, 200)
	f.poll(local, id, "denied")
	id = f.start(local)
	f.m.pending[id].ExpiresAt = time.Now().Add(-time.Second)
	f.admin("confirm", `{"id":"`+id+`","allow":true,"permissions":["chat"]}`, 404)
	f.poll(local, id, "expired")
}

func TestOnlyOneClaim(t *testing.T) {
	f := setup(t)
	id := f.start(local)
	f.approve(id)
	var wg sync.WaitGroup
	claims := make(chan bool, 10)
	for range cap(claims) {
		wg.Go(func() {
			r := request(local, "/api/pair/poll", `{"id":"`+id+`"}`)
			w := httptest.NewRecorder()
			f.m.Public(nil).ServeHTTP(w, r)
			if w.Code != 200 {
				t.Errorf("poll status %d", w.Code)
			}
			if len(w.Result().Cookies()) > 0 {
				claims <- true
			}
		})
	}
	wg.Wait()
	if len(claims) != 1 || len(f.m.devices) != 1 {
		t.Fatal("expected exactly one successful claim")
	}
}

func TestOriginCSRFAndLogout(t *testing.T) {
	f := setup(t)
	b := f.pair(local)
	f.api(b.req("/api/tasks", `{}`), 200)
	for _, update := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("Origin", remote) },
		func(r *http.Request) { r.Header.Add("Origin", remote) },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.Header.Del("X-CSRF-Token") },
		func(r *http.Request) { r.Host = "wrong.example.org" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1234"; r.Header.Set("X-Forwarded-For", "127.0.0.1") },
	} {
		r := b.req("/api/tasks", `{}`)
		update(r)
		f.api(r, 403)
	}
	r := b.req("/api/tasks", `{}`)
	r.Header.Set("Content-Type", "text/plain")
	f.api(r, 415)
	r = b.req("/api/events", "")
	r.Header.Del("Origin")
	f.api(r, 200)
	f.api(b.req("/api/logout", `{}`), 200)
	f.api(b.req("/api/session", ""), 401)
	f.checkRevoked(b)
}

func (f *fixture) checkRevoked(b browser) {
	f.t.Helper()
	select {
	case id := <-f.revoked:
		if id != b.Device.ID {
			f.t.Fatalf("wrong revoked device: %s", id)
		}
	case <-time.After(2 * time.Second):
		f.t.Fatal("missing cancellation hook")
	}
	if _, err := f.m.Check(context.Background(), b.Device.ID); !errors.Is(err, ErrUnauthorized) {
		f.t.Fatalf("tool still authorized: %v", err)
	}
}

func TestRevokeAndDisableRemote(t *testing.T) {
	f := setup(t)
	f.api(request(remote, "/", ""), 403)
	f.admin("remote", `{"enabled":true}`, 200)
	f.api(request(remote, "/", ""), 200)
	a, b, c := f.pair(local), f.pair(remote), f.pair(remote)
	f.admin("revoke", `{"id":"`+b.Device.ID+`"}`, 200)
	f.checkRevoked(b)
	f.api(b.req("/api/session", ""), 401)
	f.api(c.req("/api/session", ""), 200)
	pending := f.start(remote)
	f.approve(pending)
	f.poll(local, pending, "expired")
	waiting := f.start(remote)
	code := f.invite()
	opened, done := make(chan struct{}), make(chan struct{})
	stream := f.m.Public(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(opened)
		<-r.Context().Done()
		close(done)
	}))
	go stream.ServeHTTP(httptest.NewRecorder(), c.req("/api/events", ""))
	select {
	case <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not open")
	}
	f.admin("remote", `{"enabled":false}`, 200)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream not closed")
	}
	f.checkRevoked(c)
	f.api(a.req("/api/session", ""), 200)
	f.api(c.req("/api/events", ""), 403)
	f.admin("remote", `{"enabled":true}`, 200)
	f.poll(remote, pending, "expired")
	f.poll(remote, waiting, "expired")
	f.api(request(remote, "/api/pair/start", `{"code":"`+code+`","name":"phone"}`), 403)
	f.admin("remote", `{"enabled":false}`, 200)
	f.m.Close()
	f.open(remote)
	f.api(c.req("/api/events", ""), 403)
	f.admin("remote", `{"enabled":true}`, 200)
	f.api(c.req("/api/events", ""), 401)
	f.api(a.req("/api/session", ""), 200)
}

func TestPersistenceAndExpiration(t *testing.T) {
	f := setup(t)
	f.admin("remote", `{"enabled":true}`, 200)
	b := f.pair(remote)
	var stored string
	if err := f.db.QueryRow(`SELECT digest FROM access_devices`).Scan(&stored); err != nil ||
		stored != digest(b.cookie.Value) || stored == b.cookie.Value {
		t.Fatalf("incorrect token storage: %v", err)
	}
	f.m.Close()
	f.open(remote)
	f.api(b.req("/api/session", ""), 200)
	d, err := f.m.Check(t.Context(), b.Device.ID)
	if err != nil {
		t.Fatal(err)
	}
	d.Permissions[1] = "write"
	if d, _ = f.m.Check(t.Context(), b.Device.ID); d.Has("write") {
		t.Fatal("caller changed device grant")
	}
	f.m.Close()
	if _, err := f.db.Exec(`UPDATE access_devices SET expires=?`, time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	f.open(remote)
	f.api(b.req("/api/session", ""), 401)
	c := f.pair(remote)
	f.m.Close()
	f.open("https://other.example.org")
	f.api(c.req("/api/session", ""), 403)
	if _, err := f.m.Check(t.Context(), c.Device.ID); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("device restored for changed origin")
	}
}

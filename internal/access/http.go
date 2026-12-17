package access

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"path"
	"strings"
	"time"
)

func reply(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func ok(w http.ResponseWriter) {
	reply(w, 200, map[string]bool{"ok": true})
}

func fail(w http.ResponseWriter, code int, message string) {
	reply(w, code, map[string]string{"error": message})
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid request")
		return false
	}
	return true
}

func cookieName(r *http.Request) string {
	if r.TLS != nil {
		return "__Host-xuan"
	}
	return "xuan-local"
}

func setCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	c := &http.Cookie{
		Name: cookieName(r), Value: token, Path: "/", Secure: r.TLS != nil,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expires,
	}
	if token == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func (m *Manager) origin(r *http.Request) string {
	if r.TLS != nil {
		m.mu.Lock()
		enabled := m.remote && !m.closed
		m.mu.Unlock()
		if enabled && "https://"+r.Host == m.cfg.Origin {
			return m.cfg.Origin
		}
	} else if "http://"+r.Host == m.cfg.LocalOrigin {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil && net.ParseIP(host).IsLoopback() {
			return m.cfg.LocalOrigin
		}
	}
	return ""
}

// Public wraps the browser API and static UI. Only static GET/HEAD and the
// two pairing endpoints bypass device authentication. Forwarded headers have
// no authority; the browser TLS connection must terminate here.
func (m *Manager) Public(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Preserve Origin on same-origin POSTs while omitting cross-site referrers.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		origin := m.origin(r)
		if origin == "" {
			fail(w, 403, "access unavailable")
			return
		}
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		p := r.URL.Path
		if p == "/admin" || strings.HasPrefix(p, "/admin/") || path.Clean(p) != p || r.URL.RawPath != "" {
			fail(w, 404, "not found")
			return
		}
		write := r.Method != http.MethodGet && r.Method != http.MethodHead
		if p != "/api" && !strings.HasPrefix(p, "/api/") {
			if write {
				fail(w, 405, "method not allowed")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		origins := r.Header.Values("Origin")
		if (write || len(origins) > 0) && (len(origins) != 1 || origins[0] != origin) {
			fail(w, 403, "invalid origin")
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			fail(w, 403, "cross-site request denied")
			return
		}
		if write {
			if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
				fail(w, 415, "expected JSON")
				return
			}
		}
		if r.Method == http.MethodPost {
			switch p {
			case "/api/pair/start":
				m.start(w, r, origin)
				return
			case "/api/pair/poll":
				m.poll(w, r, origin)
				return
			}
		}
		cookie, err := r.Cookie(cookieName(r))
		if err != nil {
			fail(w, 401, "pairing required")
			return
		}
		m.mu.Lock()
		s := m.byDigest[digest(cookie.Value)]
		if !m.allowed(s) || s.origin != origin {
			m.mu.Unlock()
			fail(w, 401, "pairing required")
			return
		}
		i := identity{device: s.device.clone(), csrf: digest("csrf:" + cookie.Value)}
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(s.ctx, cancel)
		m.mu.Unlock()
		defer stop()
		defer cancel()
		if write && subtle.ConstantTimeCompare([]byte(i.csrf), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
			fail(w, 403, "invalid CSRF token")
			return
		}
		if p == "/api/logout" && r.Method == http.MethodPost {
			if err := m.revoke(r.Context(), i.device.ID); err != nil {
				fail(w, 500, "could not revoke device")
				return
			}
			setCookie(w, r, "", time.Unix(1, 0))
			ok(w)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, identityKey{}, i)))
	})
}

// Admin handles status, remote, invites, pending, confirm, devices and revoke.
// It delegates only /admin/* requests on a Unix socket to the supplied handler.
func (m *Manager) Admin(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /admin/invites", m.inviteCode)
	mux.HandleFunc("GET /admin/pending", m.listPending)
	mux.HandleFunc("POST /admin/confirm", m.confirm)
	mux.HandleFunc("GET /admin/status", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		remote := m.remote
		m.mu.Unlock()
		reply(w, 200, map[string]any{"url": m.cfg.LocalOrigin, "origin": m.cfg.Origin, "remote": remote})
	})
	mux.HandleFunc("POST /admin/remote", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Enabled *bool }
		if !decode(w, r, &req) {
			return
		}
		if req.Enabled == nil || *req.Enabled && m.cfg.Origin == "" {
			fail(w, 400, "expected enabled flag and configured HTTPS for remote access")
			return
		}
		if err := m.setRemote(r.Context(), *req.Enabled); err != nil {
			fail(w, 500, "could not update remote access")
			return
		}
		ok(w)
	})
	mux.HandleFunc("GET /admin/devices", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		list := []Device{}
		for _, s := range m.devices {
			if m.allowed(s) {
				list = append(list, s.device.clone())
			}
		}
		m.mu.Unlock()
		reply(w, 200, map[string]any{"devices": list})
	})
	mux.HandleFunc("POST /admin/revoke", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID string }
		if !decode(w, r, &req) {
			return
		}
		if err := m.revoke(r.Context(), req.ID); err != nil {
			if err == ErrUnauthorized {
				fail(w, 404, "device not found")
			} else {
				fail(w, 500, "could not revoke device")
			}
			return
		}
		ok(w)
	})
	if next != nil {
		mux.Handle("/admin/", next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, unix := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); !unix ||
			r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			fail(w, 403, "local management socket required")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

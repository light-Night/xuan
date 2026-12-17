package access

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	pairLifetime    = 5 * time.Minute
	sessionLifetime = 30 * 24 * time.Hour
	maxAttempts     = 5
	maxPending      = 16
)

type invitation struct {
	digest  string
	expires time.Time
	misses  int
}

type pairing struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Phrase    string    `json:"phrase"`
	ExpiresAt time.Time `json:"expiresAt"`

	origin      string
	status      string
	permissions []string
}

// Only one unused invitation at a time. A single global attempt budget works
// even when the relay makes every incoming connection appear to be loopback.
func (m *Manager) inviteCode(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}) {
		return
	}
	code := rand.Text()[:10]
	expires := time.Now().UTC().Add(pairLifetime)
	m.mu.Lock()
	m.invite = &invitation{digest: digest(code), expires: expires}
	m.mu.Unlock()
	reply(w, 200, map[string]any{"code": code, "expiresAt": expires})
}

func (m *Manager) prune() {
	now := time.Now()
	for id, p := range m.pending {
		if !now.Before(p.ExpiresAt) {
			delete(m.pending, id)
		}
	}
}

func (m *Manager) start(w http.ResponseWriter, r *http.Request, origin string) {
	var req struct{ Code, Name string }
	if !decode(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > 64 ||
		strings.IndexFunc(req.Name, func(c rune) bool { return !unicode.IsPrint(c) }) >= 0 {
		fail(w, 400, "invalid device name")
		return
	}
	code := digest(strings.ToUpper(strings.TrimSpace(req.Code)))
	m.mu.Lock()
	m.prune()
	i := m.invite
	if m.closed || origin != m.cfg.LocalOrigin && !m.remote || i == nil ||
		!time.Now().Before(i.expires) || subtle.ConstantTimeCompare([]byte(i.digest), []byte(code)) != 1 {
		if i != nil {
			i.misses++
			if i.misses >= maxAttempts {
				m.invite = nil
			}
		}
		m.mu.Unlock()
		fail(w, 403, "invalid or expired invitation")
		return
	}
	if len(m.pending) >= maxPending {
		m.mu.Unlock()
		fail(w, 429, "too many pending pairings")
		return
	}
	m.invite = nil
	text := rand.Text()
	p := &pairing{
		ID: randomToken(), Name: req.Name, Phrase: fmt.Sprintf("%s-%s-%s", text[:3], text[3:6], text[6:9]),
		ExpiresAt: i.expires, origin: origin, status: "pending",
	}
	m.pending[p.ID] = p
	m.mu.Unlock()
	reply(w, 200, map[string]any{"id": p.ID, "phrase": p.Phrase, "expiresAt": p.ExpiresAt})
}

func (m *Manager) listPending(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	m.prune()
	list := []pairing{}
	for _, p := range m.pending {
		if p.status == "pending" {
			list = append(list, *p)
		}
	}
	m.mu.Unlock()
	reply(w, 200, map[string]any{"pending": list})
}

func validPermissions(perms []string) bool {
	if !slices.Contains(perms, "chat") {
		return false
	}
	for i, permission := range perms {
		switch permission {
		case "chat", "read", "write", "network", "command", "mcp", "cloud", "memory":
		default:
			return false
		}
		if slices.Contains(perms[:i], permission) {
			return false
		}
	}
	return true
}

func (m *Manager) confirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID          string
		Allow       *bool
		Permissions []string
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Allow == nil || *req.Allow && !validPermissions(req.Permissions) {
		fail(w, 400, "invalid pairing decision or permissions")
		return
	}
	m.mu.Lock()
	m.prune()
	p := m.pending[req.ID]
	if p == nil || p.status != "pending" {
		m.mu.Unlock()
		fail(w, 404, "no pending pairing")
		return
	}
	p.status = "denied"
	if *req.Allow {
		p.status = "approved"
		p.permissions = req.Permissions
	}
	m.mu.Unlock()
	ok(w)
}

func (m *Manager) poll(w http.ResponseWriter, r *http.Request, origin string) {
	var req struct{ ID string }
	if !decode(w, r, &req) {
		return
	}
	m.mu.Lock()
	m.prune()
	p := m.pending[req.ID]
	if p == nil || p.origin != origin || m.closed || origin != m.cfg.LocalOrigin && !m.remote {
		m.mu.Unlock()
		reply(w, 200, map[string]string{"status": "expired"})
		return
	}
	status := p.status
	if status == "approved" {
		// Poll ID is a single-use 256-bit bearer capability, never a URL
		// parameter. A successful claim replaces it with an unrelated cookie.
		token := randomToken()
		expires := time.Now().UTC().Add(sessionLifetime).Truncate(time.Second)
		d := Device{ID: randomToken(), Name: p.Name, Permissions: p.permissions, ExpiresAt: expires}
		s := &session{device: d, origin: origin, digest: digest(token)}
		perms, _ := json.Marshal(d.Permissions)
		_, err := m.db.ExecContext(r.Context(), `INSERT INTO access_devices
			(id,name,permissions,origin,digest,expires) VALUES(?,?,?,?,?,?)`,
			d.ID, d.Name, string(perms), origin, s.digest, expires.Unix())
		if err != nil {
			m.mu.Unlock()
			fail(w, 500, "could not store device")
			return
		}
		m.register(s)
		setCookie(w, r, token, expires)
	}
	if status != "pending" {
		delete(m.pending, req.ID)
	}
	m.mu.Unlock()
	reply(w, 200, map[string]string{"status": status})
}

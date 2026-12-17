// Package access owns browser pairing and device sessions for one xuand process.
// Only the private Unix socket may grant permissions or enable remote access.
//
// Mount Manager.Public on both loopback listeners and Manager.Admin on the
// ListenAdmin socket. Public supplies DeviceFrom and CSRFFrom for /api/session
// and cancels authenticated requests (including SSE) on revocation. Detached
// tasks must use Manager.Check before execution and be canceled by OnRevoke.
// POST /admin/remote with enabled=false drops remote grants, pending remote
// pairings and outstanding invitations; existing local sessions remain usable.
// Only explicit re-enablement and fresh pairing can restore remote access.
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"slices"
	"sync"
	"time"
)

type Config struct {
	LocalOrigin string // loopback HTTP origin
	Origin      string // optional public HTTPS origin
	// OnRevoke must stop tasks and invalidate approvals owned by this ID.
	// It runs outside the manager lock, also on logout, expiry and remote shutdown.
	OnRevoke func(deviceID string)
}

type Device struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

func (d Device) Has(permission string) bool {
	return slices.Contains(d.Permissions, permission)
}

func (d Device) clone() Device {
	d.Permissions = slices.Clone(d.Permissions)
	return d
}

type identity struct {
	device Device
	csrf   string
}

type identityKey struct{}

func DeviceFrom(ctx context.Context) (Device, bool) {
	i, ok := ctx.Value(identityKey{}).(identity)
	return i.device.clone(), ok
}

func CSRFFrom(ctx context.Context) string {
	i, _ := ctx.Value(identityKey{}).(identity)
	return i.csrf
}

type session struct {
	device Device
	origin string
	digest string
	timer  *time.Timer
	ctx    context.Context
	cancel context.CancelFunc
}

type Manager struct {
	db  *sql.DB
	cfg Config

	// Serialize changes with registration of authenticated requests. Once a
	// device is removed, no new stream can subscribe to its cancellation signal.
	mu       sync.Mutex
	closed   bool
	remote   bool
	devices  map[string]*session
	byDigest map[string]*session
	invite   *invitation
	pending  map[string]*pairing
}

var ErrUnauthorized = errors.New("device not authorized")

func validOrigin(raw string, local bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || raw != u.Scheme+"://"+u.Host || u.User != nil {
		return false
	}
	if local {
		return u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost")
	}
	return u.Scheme == "https"
}

const schema = `
CREATE TABLE IF NOT EXISTS access_devices (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, permissions TEXT NOT NULL,
	origin TEXT NOT NULL, digest TEXT UNIQUE NOT NULL, expires INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS access_remote (
	id INTEGER PRIMARY KEY CHECK(id=1), origin TEXT NOT NULL
);`

// New restores active devices from the daemon's SQLite database. Invitations
// and unclaimed approvals are deliberately process-local and die on restart.
func New(db *sql.DB, cfg Config) (*Manager, error) {
	if db == nil || !validOrigin(cfg.LocalOrigin, true) || (cfg.Origin != "" && !validOrigin(cfg.Origin, false)) {
		return nil, errors.New("access requires a database, loopback HTTP origin and optional HTTPS origin")
	}
	m := &Manager{
		db: db, cfg: cfg, devices: make(map[string]*session),
		byDigest: make(map[string]*session), pending: make(map[string]*pairing),
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Changing or removing the public origin requires explicit re-enablement.
	if _, err := tx.Exec(`DELETE FROM access_remote WHERE origin <> ?`, cfg.Origin); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM access_remote)`).Scan(&m.remote); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM access_devices WHERE expires <= ? OR
		(origin <> ? AND origin NOT IN (SELECT origin FROM access_remote))`,
		time.Now().Unix(), cfg.LocalOrigin); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT id, name, permissions, origin, digest, expires FROM access_devices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var restored []*session
	for rows.Next() {
		s := &session{}
		var permissions string
		var expires int64
		if err := rows.Scan(&s.device.ID, &s.device.Name, &permissions, &s.origin, &s.digest, &expires); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(permissions), &s.device.Permissions); err != nil {
			return nil, err
		}
		s.device.ExpiresAt = time.Unix(expires, 0).UTC()
		restored = append(restored, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range restored {
		m.register(s)
	}
	return m, nil
}

func randomToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (m *Manager) register(s *session) {
	m.devices[s.device.ID] = s
	m.byDigest[s.digest] = s
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.timer = time.AfterFunc(time.Until(s.device.ExpiresAt), func() {
		m.mu.Lock()
		if m.devices[s.device.ID] != s {
			m.mu.Unlock()
			return
		}
		// Expired records cannot be restored, even if SQLite is unavailable.
		m.remove(s)
		m.mu.Unlock()
		m.notify(s.device.ID)
	})
}

func (m *Manager) remove(s *session) {
	delete(m.devices, s.device.ID)
	delete(m.byDigest, s.digest)
	s.timer.Stop()
	s.cancel()
}

func (m *Manager) notify(id string) {
	if m.cfg.OnRevoke != nil {
		m.cfg.OnRevoke(id)
	}
}

func (m *Manager) allowed(s *session) bool {
	return !m.closed && s != nil && (s.origin == m.cfg.LocalOrigin || m.remote && s.origin == m.cfg.Origin) &&
		s.device.Has("chat") && time.Now().Before(s.device.ExpiresAt)
}

// Check revalidates an already authenticated device ID just before performing
// work. Never use an ID from a browser request as proof of identity.
func (m *Manager) Check(ctx context.Context, deviceID string) (Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Device{}, err
	}
	s := m.devices[deviceID]
	if !m.allowed(s) {
		return Device{}, ErrUnauthorized
	}
	return s.device.clone(), nil
}

func (m *Manager) revoke(ctx context.Context, id string) error {
	m.mu.Lock()
	s := m.devices[id]
	if s == nil {
		m.mu.Unlock()
		return ErrUnauthorized
	}
	if _, err := m.db.ExecContext(ctx, `DELETE FROM access_devices WHERE id=?`, id); err != nil {
		m.mu.Unlock()
		return err
	}
	m.remove(s)
	m.mu.Unlock()
	m.notify(id)
	return nil
}

func (m *Manager) setRemote(ctx context.Context, enabled bool) error {
	m.mu.Lock()
	var revoked []string
	defer func() {
		m.mu.Unlock()
		for _, id := range revoked {
			m.notify(id)
		}
	}()
	if m.closed || enabled && m.cfg.Origin == "" {
		return errors.New("remote HTTPS unavailable")
	}
	if enabled {
		if _, err := m.db.ExecContext(ctx, `INSERT OR REPLACE INTO access_remote VALUES (1,?)`, m.cfg.Origin); err != nil {
			return err
		}
		m.remote = true
		return nil
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM access_remote`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM access_devices WHERE origin <> ?`, m.cfg.LocalOrigin); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.remote = false
	m.invite = nil
	for id, p := range m.pending {
		if p.origin != m.cfg.LocalOrigin {
			delete(m.pending, id)
		}
	}
	for id, s := range m.devices {
		if s.origin != m.cfg.LocalOrigin {
			m.remove(s)
			revoked = append(revoked, id)
		}
	}
	return nil
}

// Close cancels all HTTP streams but leaves durable grants and the DB intact.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.invite = nil
	clear(m.pending)
	for _, s := range m.devices {
		m.remove(s)
	}
}

package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func all() Permissions {
	return Grants([]string{"read", "write", "network", "mcp", "command"}, []string{"notes"})
}

func scope() Scope {
	return Scope{DeviceID: "phone", TaskID: "task", Device: all(), Task: all(), Authorized: func() bool { return true }}
}

func engine(t *testing.T, c Config) *Engine {
	t.Helper()
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func approve(t *testing.T, e *Engine) func(Approval) {
	t.Helper()
	return func(a Approval) {
		t.Helper()
		if err := e.Decide("phone", "task", a.ID, true); err != nil {
			t.Fatal(err)
		}
	}
}

func fileConfig(t *testing.T) Config {
	t.Helper()
	return Config{Allow: all(), Roots: map[string]string{"notes": t.TempDir()}, Writable: map[string]bool{"notes": true}, PreapproveReads: true}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalBindingAndFileVersions(t *testing.T) {
	cfg := fileConfig(t)
	cfg.PreapproveReads = false
	e := engine(t, cfg)
	call := Call{Kind: Write, Root: "notes", Path: "day.md", Content: "new\n"}
	name := filepath.Join(cfg.Roots["notes"], call.Path)
	write(t, name, "old\n")
	for _, kind := range []string{Write, Read} {
		call.Kind = kind
		_, err := e.Execute(t.Context(), scope(), call, func(a Approval) {
			if kind == Write && (!strings.Contains(a.Detail, "-old\n+new\n") || a.Target != "notes/day.md") {
				t.Fatalf("bad preview: %+v", a)
			}
			if e.Decide("other", "task", a.ID, true) == nil || e.Decide("phone", "other", a.ID, true) == nil {
				t.Fatal("unbound approval")
			}
			write(t, name, "changed since "+kind)
			approve(t, e)(a)
			if e.Decide("phone", "task", a.ID, true) == nil {
				t.Fatal("approval reused")
			}
		})
		if !errors.Is(err, ErrChanged) {
			t.Fatalf("%s stale version: %v", kind, err)
		}
	}
	call.Kind = Write
	if _, err := e.Execute(t.Context(), scope(), call, approve(t, e)); err != nil {
		t.Fatal(err)
	}
	call.Kind = Read
	r, err := e.Execute(t.Context(), scope(), call, approve(t, e))
	if err != nil || !r.Untrusted || r.Text != "new\n" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestConsentRejectionExpiryAndCancellation(t *testing.T) {
	for _, mode := range []string{"denied", "expired", "cancelled", "revoked", "missing"} {
		t.Run(mode, func(t *testing.T) {
			cfg := fileConfig(t)
			if mode == "expired" {
				cfg.ApprovalTTL = 10 * time.Millisecond
			}
			e := engine(t, cfg)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := scope()
			allowed := true
			s.Authorized = func() bool { return allowed }
			want := ErrDenied
			var id string
			var cb func(Approval)
			if mode != "missing" {
				cb = func(a Approval) {
					id = a.ID
					switch mode {
					case "cancelled":
						want = context.Canceled
						cancel()
					case "revoked":
						allowed = false
						approve(t, e)(a)
					case "expired":
						want = ErrExpired
					default:
						if err := e.Decide("phone", "task", id, false); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			_, err := e.Execute(ctx, s, Call{Kind: Write, Root: "notes", Path: "new", Content: "data"}, cb)
			if !errors.Is(err, want) || e.Decide("phone", "task", id, true) == nil {
				t.Fatalf("got %v, want %v, or stale approval accepted", err, want)
			}
			files, err := os.ReadDir(cfg.Roots["notes"])
			if err != nil || len(files) != 0 {
				t.Fatalf("unexpected changes: %v %v", files, err)
			}
		})
	}
}

func TestNoConcurrentReplay(t *testing.T) {
	cfg := fileConfig(t)
	e := engine(t, cfg)
	var wins atomic.Int32
	_, err := e.Execute(t.Context(), scope(), Call{Kind: Write, Root: "notes", Path: "created", Content: "value"}, func(a Approval) {
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if e.Decide("phone", "task", a.ID, true) == nil {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
	})
	if err != nil || wins.Load() != 1 {
		t.Fatalf("approved %d times; %v", wins.Load(), err)
	}
	r, err := e.Execute(t.Context(), scope(), Call{Kind: Read, Root: "notes", Path: "created"}, nil)
	if err != nil || r.Text != "value" {
		t.Fatalf("%+v, %v", r, err)
	}
}

func TestConflictingWritesRequireNewApproval(t *testing.T) {
	cfg := fileConfig(t)
	e := engine(t, cfg)
	for _, existing := range []bool{false, true} {
		if existing {
			write(t, filepath.Join(cfg.Roots["notes"], "shared"), "old")
		}
		first := Call{Kind: Write, Root: "notes", Path: "shared", Content: "stale"}
		_, err := e.Execute(t.Context(), scope(), first, func(a Approval) {
			second := first
			second.Content = "newer"
			if _, err := e.Execute(t.Context(), scope(), second, approve(t, e)); err != nil {
				t.Fatal(err)
			}
			approve(t, e)(a)
		})
		if !errors.Is(err, ErrChanged) {
			t.Fatalf("expected stale write refusal: %v", err)
		}
		r, err := e.Execute(t.Context(), scope(), Call{Kind: Read, Root: "notes", Path: "shared"}, nil)
		if err != nil || r.Text != "newer" {
			t.Fatalf("lost update: %+v %v", r, err)
		}
	}
}

func TestIntersectionAndLocalOnly(t *testing.T) {
	cfg := fileConfig(t)
	e := engine(t, cfg)
	write(t, filepath.Join(cfg.Roots["notes"], "sample"), "value")
	never := func(Approval) { t.Fatal("published denied request") }
	read := Call{Kind: Read, Root: "notes", Path: "sample"}
	for _, f := range []func(*Scope){
		func(s *Scope) { s.Device.Read = false },
		func(s *Scope) { s.Task.Read = false },
		func(s *Scope) { s.Task = Grants([]string{"read"}, nil) },
		func(s *Scope) { s.Task.Roots = nil },
		func(s *Scope) { s.Device.Roots = []string{"other"} },
		func(s *Scope) { s.Authorized = nil },
		func(s *Scope) { s.DeviceID = "" },
	} {
		s := scope()
		f(&s)
		if _, err := e.Execute(t.Context(), s, read, never); !errors.Is(err, ErrDenied) {
			t.Fatalf("%+v: %v", s, err)
		}
	}
	s := scope()
	s.LocalOnly = true
	for _, kind := range []string{Web, Search, CommandKind, MCP, "unknown"} {
		if _, err := e.Execute(t.Context(), s, Call{Kind: kind}, never); !errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v", kind, err)
		}
	}
	cfg.Allow.Read = false
	cfg.Writable["notes"] = false
	e = engine(t, cfg)
	for _, kind := range []string{Read, Write} {
		read.Kind = kind
		if _, err := e.Execute(t.Context(), s, read, never); !errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestRootContainmentAndTextRestrictions(t *testing.T) {
	cfg := fileConfig(t)
	cfg.MaxBytes = 8
	e := engine(t, cfg)
	base, out := cfg.Roots["notes"], t.TempDir()
	write(t, filepath.Join(out, "outside"), "private")
	for name, target := range map[string]string{"link": out, "file": filepath.Join(out, "outside")} {
		if err := os.Symlink(target, filepath.Join(base, name)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(base, "large"), "123456789")
	write(t, filepath.Join(base, "binary"), "a\x00b")
	for _, path := range []string{"../outside", "/etc/passwd", ".", "link/outside", "file", "large", "binary"} {
		for _, kind := range []string{Read, Write} {
			call := Call{Kind: kind, Root: "notes", Path: path, Content: "abc"}
			if _, err := e.Execute(t.Context(), scope(), call, func(Approval) { t.Fatal("asked to approve invalid target", path) }); err == nil {
				t.Errorf("%s accepted %s", kind, path)
			}
		}
	}
	s := scope()
	s.Task.Read = false
	write(t, filepath.Join(base, "private"), "secret")
	if _, err := e.Execute(t.Context(), s, Call{Kind: Write, Root: "notes", Path: "private"}, func(Approval) { t.Fatal("write-only leaked a diff") }); !errors.Is(err, ErrDenied) {
		t.Fatalf("expected read denial: %v", err)
	}
	if err := os.Rename(base, base+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, base); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(t.Context(), scope(), Call{Kind: Read, Root: "notes", Path: "outside"}, nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("replaced root allowed: %v", err)
	}
}

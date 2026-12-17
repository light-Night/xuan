package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublicWebPolicy(t *testing.T) {
	for _, name := range []string{
		"0.0.0.0", "10.1.2.3", "127.0.0.1", "169.254.169.254", "100.64.1.2",
		"192.168.1.2", "192.0.2.1", "198.18.0.1", "240.0.0.1", "224.0.0.1",
		"::1", "::ffff:127.0.0.1", "fe80::1", "fdab::1", "64:ff9b::1", "2001:db8::1", "2002::1",
	} {
		if publicIP(netip.MustParseAddr(name)) {
			t.Errorf("not public: %s", name)
		}
	}
	for _, name := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicIP(netip.MustParseAddr(name)) {
			t.Errorf("public address rejected: %s", name)
		}
	}
	for _, raw := range []string{"file:///etc/passwd", "http://user:pass@example.org", "ftp://example.org", "https://[::1%25zone]/"} {
		if _, err := parseURL(raw); err == nil {
			t.Errorf("URL accepted: %s", raw)
		}
	}
	for _, raw := range []string{"http://example.org", "https://example.org/?token=value", "https://user:pass@example.org"} {
		if serviceURL(raw) {
			t.Errorf("service URL accepted: %s", raw)
		}
	}
	e := engine(t, Config{Allow: all()})
	if _, err := e.Execute(t.Context(), scope(), Call{Kind: Web, URL: "http://127.0.0.1:1/"}, func(Approval) {
		t.Fatal("offered approval for loopback")
	}); !errors.Is(err, ErrDenied) {
		t.Fatalf("web reached loopback: %v", err)
	}
	if _, err := publicDial(t.Context(), "tcp", "[::ffff:127.0.0.1]:1"); !errors.Is(err, ErrDenied) {
		t.Fatalf("dial allowed a non-public address: %v", err)
	}
}

func TestRedirectChecks(t *testing.T) {
	cl := client(scope(), true)
	previous, _ := http.NewRequest(http.MethodGet, "https://example.org/path?secret", nil)
	for _, raw := range []string{"http://example.org", "https://user@example.org", "ftp://example.org",
		"https://localhost", "https://[::1]", "https://169.254.169.254", "https://printer.local/"} {
		next, _ := http.NewRequest(http.MethodGet, raw, nil)
		if err := cl.CheckRedirect(next, []*http.Request{previous}); err == nil {
			t.Errorf("unsafe redirect: %s", raw)
		}
	}
	next, _ := http.NewRequest(http.MethodGet, "https://other.example.org", nil)
	next.Header.Set("Referer", previous.URL.String())
	if cl.CheckRedirect(next, []*http.Request{previous}) != nil || next.Header.Get("Referer") != "" {
		t.Fatal("redirect leaked original target")
	}
	if cl.CheckRedirect(next, []*http.Request{previous, previous, previous, previous, previous, previous}) == nil {
		t.Fatal("redirect limit ignored")
	}
}

func TestSearchAndResponseLimits(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != "GET" || r.URL.Path != "/search" || len(r.URL.Query()) != 1 {
			t.Errorf("unexpected search request %s %s", r.Method, r.URL)
		}
		switch r.URL.Query().Get("q") {
		case "a b&lang=中文":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"hits":[]}`)
		case "redirect":
			http.Redirect(w, r, "/other", http.StatusFound)
		case "binary":
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, "invalid")
		case "oversize":
			fmt.Fprint(w, strings.Repeat("a", 17))
		default:
			http.Error(w, "secret", http.StatusBadGateway)
		}
	}))
	defer server.Close()
	e := engine(t, Config{Allow: all(), SearchURL: server.URL + "/search", MaxBytes: 16})
	for i, tc := range []struct {
		query string
		want  error
	}{
		{"a b&lang=中文", nil}, {"redirect", ErrDenied}, {"binary", ErrInvalid}, {"oversize", ErrLimit}, {"secret", ErrFailed},
	} {
		call := Call{Kind: Search, Query: tc.query}
		result, err := e.Execute(t.Context(), scope(), call, func(a Approval) {
			if a.Detail != tc.query || a.Target != server.URL+"/search" || count.Load() != int32(i) {
				t.Fatalf("wrong approval or called before consent: %+v", a)
			}
			approve(t, e)(a)
		})
		if !errors.Is(err, tc.want) || err == nil && (!result.Untrusted || result.Text != `{"hits":[]}`) {
			t.Errorf("%s: %+v %v", tc.query, result, err)
		}
	}
}

func TestInFlightCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "unfinished")
		w.(http.Flusher).Flush()
		cancel()
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(3 * time.Second):
		}
	}))
	defer server.Close()
	e := engine(t, Config{Allow: all(), SearchURL: server.URL})
	r, err := e.Execute(ctx, scope(), Call{Kind: Search, Query: "foo"}, approve(t, e))
	if !errors.Is(err, context.Canceled) || r.Text != "" {
		t.Fatalf("cancellation: %+v %v", r, err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("request not cancelled upstream")
	}
}

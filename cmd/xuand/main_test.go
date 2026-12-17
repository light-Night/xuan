package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDaemonBoundaries(t *testing.T) {
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "localhost:0"} {
		if l, err := loopback(addr); err == nil {
			l.Close()
			t.Fatalf("accepted non-literal or wildcard address %q", addr)
		}
	}
	if err := serve(t.Context(), options{origin: "https://example.invalid"}); err == nil {
		t.Fatal("accepted partial HTTPS configuration")
	}
}

func TestDaemonSocketAndShutdown(t *testing.T) {
	// Keep the socket path short on macOS.
	dir, err := os.MkdirTemp("/tmp", "xuan-daemon-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, options{data: dir, listen: "127.0.0.1:0"}) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "admin.sock"))
	}}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport}
	var status struct {
		URL    string
		Remote bool
	}
	for {
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://localhost/admin/status", nil)
		res, err := client.Do(req)
		if err == nil {
			defer res.Body.Close()
			if err := json.NewDecoder(res.Body).Decode(&status); err != nil {
				t.Fatal(err)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("daemon stopped before status: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !strings.HasPrefix(status.URL, "http://127.0.0.1:") || status.Remote {
		t.Fatal(status)
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", status.URL+"/admin/status", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatal("admin route served to browser")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

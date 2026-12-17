package access

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestAdminBoundary(t *testing.T) {
	f := setup(t)
	for _, p := range []string{"/admin", "/admin/config", "/%61dmin/config", "/api/../admin/status"} {
		f.api(request(local, p, ""), 404)
	}
	admin := f.m.Admin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(204)
	}))
	tcp := request(local, "/admin/status", "")
	tcp.Header.Del("Origin")
	run(t, admin, tcp, 403)
	browser := request(local, "/admin/config", "")
	ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.UnixAddr{Net: "unix"})
	run(t, admin, browser.WithContext(ctx), 403)
	browser.Header.Del("Origin")
	run(t, admin, browser.WithContext(ctx), 204)
	f.admin("remote", `{}`, 400)
	f.admin("remote", `{"enabled":true} {}`, 400)
	f.admin("remote", `{"enabled":true,"extra":false}`, 400)
	f.m.Close()
	f.open("")
	f.admin("remote", `{"enabled":true}`, 400)
	f.api(request(local, "/", ""), 200)
}

func TestUnixListener(t *testing.T) {
	f := setup(t)
	// Keep within Darwin's 104-byte Unix path limit.
	dir, err := os.MkdirTemp("/tmp", "xuan-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "admin.sock")
	if err := os.WriteFile(socket, []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenAdmin(socket); err == nil {
		t.Fatal("replaced regular file")
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: socket})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	stale.Close()
	listener, err := ListenAdmin(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	info, err := os.Stat(socket)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode: %v %v", info, err)
	}
	server := &http.Server{Handler: f.m.Admin(nil)}
	go server.Serve(listener)
	defer server.Close()
	if _, err := ListenAdmin(socket); err == nil {
		t.Fatal("replaced active listener")
	}
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	resp, err := client.Get("http://local/admin/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var status struct {
		URL, Origin string
		Remote      bool
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || status.URL != local ||
		status.Origin != remote || status.Remote || resp.StatusCode != 200 {
		t.Fatalf("status: %+v, %v", status, err)
	}
}

func TestTLSReload(t *testing.T) {
	// Use Go's disposable httptest key pair; no external network or ACME.
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	pair := server.TLS.Certificates[0]
	der, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	crt, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	write := func(t *testing.T, path, kind string, data []byte) {
		t.Helper()
		b := pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data})
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := TLSConfig(crt, key); err == nil {
		t.Fatal("accepted missing files")
	}
	write(t, crt, "CERTIFICATE", pair.Certificate[0])
	write(t, key, "PRIVATE KEY", der)
	cfg, err := TLSConfig(crt, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	f := setup(t)
	f.m.Close()
	url := "https://" + l.Addr().String()
	f.open(url)
	https := &http.Server{TLSConfig: cfg, Handler: f.m.Public(http.HandlerFunc(sessionHandler))}
	go https.ServeTLS(l, "", "")
	defer https.Close()
	client := server.Client() // trusts only the test CA
	client.Timeout = 3 * time.Second
	for _, want := range []int{403, 401} {
		resp, err := client.Get(url + "/api/session")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want || resp.TLS.Version != tls.VersionTLS13 {
			t.Fatalf("unexpected HTTPS response %d or TLS version %x", resp.StatusCode, resp.TLS.Version)
		}
		if want == 403 {
			f.admin("remote", `{"enabled":true}`, 200)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		cfg, err := TLSConfig(crt, key)
		if err != nil || cfg.MinVersion != tls.VersionTLS13 {
			t.Fatalf("invalid TLS configuration: %v", err)
		}
		old, _ := cfg.GetCertificate(nil)
		write(t, key, "PRIVATE KEY", []byte("partial"))
		time.Sleep(61 * time.Second) // virtual synctest clock
		retained, err := cfg.GetCertificate(nil)
		if err != nil || retained.PrivateKey != old.PrivateKey {
			t.Fatal("lost last good key during renewal")
		}
		write(t, key, "PRIVATE KEY", der)
		time.Sleep(61 * time.Second)
		reloaded, err := cfg.GetCertificate(nil)
		if err != nil || reloaded.PrivateKey == old.PrivateKey {
			t.Fatal("renewed key was not reloaded")
		}
	})
}

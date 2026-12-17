package access

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// ListenAdmin creates a 0600 Unix socket in a private user-owned directory.
// A stale socket from a crashed daemon may be removed, never a live listener
// or an unexpected file. Do not expose this listener through any relay.
func ListenAdmin(socketPath string) (net.Listener, error) {
	parent := filepath.Dir(socketPath)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return nil, err
	}
	dir, err := os.Lstat(parent)
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() || dir.Mode().Perm()&0077 != 0 || dir.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("admin socket requires a private user-owned directory (0700)")
	}
	if previous, err := os.Lstat(socketPath); err == nil {
		if previous.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("refusing to replace non-socket admin path")
		}
		conn, err := net.DialTimeout("unix", socketPath, time.Second)
		if err == nil {
			conn.Close()
			return nil, errors.New("admin socket already in use")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		current, err := os.Lstat(socketPath)
		if err != nil || !os.SameFile(previous, current) {
			return nil, errors.New("admin socket changed during startup")
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// TLSConfig is for the HTTPS listener (ServeTLS with empty cert/key paths).
// Refresh on the first handshake each minute so a DNS-01 renewal doesn't
// interrupt streams. Keep the last good keypair during a two-file rotation.
func TLSConfig(certFile, keyFile string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	next := time.Now().Add(time.Minute)
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			mu.Lock()
			defer mu.Unlock()
			if time.Now().After(next) {
				next = time.Now().Add(time.Minute)
				if fresh, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
					cert = fresh
				}
			}
			// tls keeps this pointer after the callback returns.
			snapshot := cert
			return &snapshot, nil
		},
	}, nil
}

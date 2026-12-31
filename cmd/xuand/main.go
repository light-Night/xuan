package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"xuan/internal/access"
	"xuan/internal/agent"
	"xuan/internal/knowledge"
	"xuan/internal/server"
	"xuan/internal/store"
	"xuan/internal/tools"
)

type options struct {
	data, listen, tlsListen, cert, key, origin string
}

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "project-command" {
		// Child of a confirmed project command. A successful exec never returns.
		_ = tools.ExecInFolder(os.Args[2:])
		os.Exit(1)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	var opts options
	flag.StringVar(&opts.data, "data", filepath.Join(home, "Library", "Application Support", "Xuan"), "private state directory")
	flag.StringVar(&opts.listen, "listen", "127.0.0.1:8787", "local HTTP loopback address")
	flag.StringVar(&opts.tlsListen, "tls-listen", "", "additional HTTPS loopback address")
	flag.StringVar(&opts.cert, "cert", "", "TLS certificate chain")
	flag.StringVar(&opts.key, "key", "", "TLS private key")
	flag.StringVar(&opts.origin, "origin", "", "public HTTPS origin")
	flag.Parse()
	if flag.NArg() > 0 {
		if flag.NArg() != 3 || flag.Arg(0) != "admin" || !strings.HasPrefix(flag.Arg(2), "/admin/") {
			log.Fatal("usage: xuand [-data DIR] admin METHOD /admin/endpoint")
		}
		if err := admin(filepath.Join(opts.data, "admin.sock"), flag.Arg(1), flag.Arg(2)); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, opts); err != nil {
		log.Fatal(err)
	}
}

func admin(socket, method, path string) error {
	client := http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       2 * time.Minute,
	}
	var body io.Reader
	if method != http.MethodGet {
		body = os.Stdin
	}
	req, err := http.NewRequest(method, "http://localhost"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if _, err := io.Copy(os.Stdout, res.Body); err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("admin: %s", res.Status)
	}
	return nil
}

func loopback(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("listener must use a literal loopback IP")
	}
	return net.Listen("tcp", addr)
}

func serve(ctx context.Context, opts options) error {
	if opts.tlsListen != "" || opts.origin != "" || opts.cert != "" || opts.key != "" {
		if opts.tlsListen == "" || opts.origin == "" || opts.cert == "" || opts.key == "" {
			return errors.New("HTTPS requires -tls-listen, -origin, -cert and -key")
		}
	}
	// Acquire the exclusive management socket before recovering any tasks.
	local, err := access.ListenAdmin(filepath.Join(opts.data, "admin.sock"))
	if err != nil {
		return err
	}
	defer local.Close()
	httpListener, err := loopback(opts.listen)
	if err != nil {
		return err
	}
	defer httpListener.Close()
	dir, err := filepath.Abs(opts.data)
	if err != nil {
		return err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(dir, "xuan.db"))
	if err != nil {
		return err
	}
	defer db.DB.Close()
	k, err := knowledge.New(db.DB)
	if err != nil {
		return err
	}
	tasks, err := agent.New(db, k, dir)
	if err != nil {
		return err
	}
	origin := "http://" + httpListener.Addr().String()
	grants, err := access.New(db.DB, access.Config{LocalOrigin: origin, Origin: opts.origin, OnRevoke: tasks.Revoke})
	if err != nil {
		return err
	}
	defer grants.Close()
	tasks.Check = grants.Check
	tasks.StartScheduler()
	app := server.Server{Store: db, Agent: tasks, Access: grants}
	public := app.Public(web)
	requests, cancelRequests := context.WithCancel(ctx)
	defer cancelRequests()
	newServer := func(handler http.Handler) *http.Server {
		return &http.Server{
			Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
			IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
			BaseContext: func(net.Listener) context.Context { return requests },
		}
	}
	var servers []*http.Server
	failed := make(chan error, 3)
	start := func(s *http.Server, l net.Listener) {
		servers = append(servers, s)
		go func() {
			if s.TLSConfig != nil {
				failed <- s.ServeTLS(l, "", "")
			} else {
				failed <- s.Serve(l)
			}
		}()
	}
	if opts.tlsListen != "" {
		https := newServer(public)
		https.TLSConfig, err = access.TLSConfig(opts.cert, opts.key)
		if err != nil {
			return err
		}
		listener, err := loopback(opts.tlsListen)
		if err != nil {
			return err
		}
		defer listener.Close()
		start(https, listener)
	}
	start(newServer(public), httpListener)
	start(newServer(app.Admin()), local)
	log.Print("Xuan listening on ", origin)
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	cancelRequests()
	tasks.Close()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		if e := s.Shutdown(shutdown); e != nil {
			_ = s.Close()
		}
	}
	return err
}

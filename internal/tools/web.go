package tools

import (
	"context"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 8192 || !validText(raw) || u.Hostname() == "" ||
		(u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		u.Fragment != "" || strings.ContainsAny(u.Hostname(), "%\\") {
		return nil, ErrInvalid
	}
	return u, nil
}

// localHost reports names that must never be reached by the web or browser
// tools: the loopback name and the mDNS/local suffixes.
func localHost(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local")
}

// Reject known non-public destinations before prompting. Names still need
// independent DNS and address checks at connection time.
func webURL(raw string) error {
	u, err := parseURL(raw)
	if err != nil {
		return err
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil && !publicIP(ip) {
		return ErrDenied
	}
	if localHost(host) {
		return ErrDenied
	}
	return nil
}

// Registered services can be local. They cannot redirect the request or
// include credentials in a URL. Only use plaintext on the loopback interface.
func serviceURL(raw string) bool {
	u, err := parseURL(raw)
	if err != nil || u.RawQuery != "" {
		return false
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	return u.Scheme == "https" || ip.IsLoopback() || u.Hostname() == "localhost"
}

// IsGlobalUnicast also includes private, documentation, benchmarking and
// transition ranges. Exclude these and accept IPv6 only in global 2000::/3.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" ||
		(ip.Is6() && ip.As16()[0]>>5 != 1) {
		return false
	}
	for _, prefix := range nonPublic {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// Check DNS at the socket boundary, including every redirect, then dial only
// a vetted literal IP. Host and TLS verification still use the original name.
func publicDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, ErrInvalid
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, ErrFailed
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, ErrDenied
		}
	}
	var dialer net.Dialer
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, ErrFailed
}

func client(s Scope, web bool) *http.Client {
	tr := &http.Transport{MaxResponseHeaderBytes: 32 << 10, DisableKeepAlives: true}
	if web {
		tr.DialContext = publicDial
	}
	return &http.Client{
		Transport: tr, // no environment HTTP proxy, cookies, or ambient auth
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !web || len(via) > 5 ||
				(via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https") {
				return ErrDenied
			}
			if err := webURL(req.URL.String()); err != nil {
				return err
			}
			req.Header.Del("Referer")
			return s.check(req.Context())
		},
	}
}

// Do not leak URL/query or transport internals through errors.
func request(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		if errors.Is(err, ErrDenied) {
			return nil, ErrDenied
		}
		return nil, ErrFailed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, ErrFailed
	}
	return resp, nil
}

func (e *Engine) fetch(ctx context.Context, s Scope, c Call) (Result, error) {
	target := c.URL
	if c.Kind == Search {
		u, _ := parseURL(e.cfg.SearchURL)
		u.RawQuery = url.Values{"q": {c.Query}}.Encode()
		target = u.String()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Result{}, ErrInvalid
	}
	req.Header.Set("Accept", "text/plain,text/html,application/json,text/markdown")
	resp, err := request(client(s, c.Kind == Web), req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	typ, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (!strings.HasPrefix(typ, "text/") && typ != "application/json") ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") &&
			!strings.EqualFold(params["charset"], "us-ascii")) {
		return Result{}, ErrInvalid
	}
	text, err := readBounded(resp.Body, e.cfg.MaxBytes)
	if authErr := s.check(ctx); authErr != nil {
		return Result{}, authErr
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Text: text, Untrusted: true}, nil
}

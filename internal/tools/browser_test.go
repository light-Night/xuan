package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBrowserPolicyAndValidation(t *testing.T) {
	e := engine(t, Config{Allow: Permissions{Browser: true}, PreapproveReads: true})
	s := scope()
	s.LocalOnly = true
	if _, err := e.Execute(t.Context(), s, Call{Kind: Browser, Action: "open", URL: "http://127.0.0.1:8080"}, approve(t, e)); err != ErrDenied {
		t.Fatalf("local-only browser call should be denied, got %v", err)
	}
	s.LocalOnly = false
	for _, call := range []Call{
		{Kind: Browser, Action: "unknown"},
		{Kind: Browser, Action: "open", URL: "file:///etc/passwd"},
		{Kind: Browser, Action: "click"},
		{Kind: Browser, Action: "type", Value: "hi"},
		{Kind: Browser, Action: "press"},
		{Kind: Browser, Action: "wait"},
		{Kind: Browser, Action: "eval"},
	} {
		if _, err := e.Execute(t.Context(), s, call, approve(t, e)); err != ErrInvalid {
			t.Fatalf("call %+v: want ErrInvalid, got %v", call, err)
		}
	}
}

func TestBrowserNavigationPolicy(t *testing.T) {
	e := engine(t, Config{Allow: Permissions{Browser: true}, PreapproveReads: true})
	for _, raw := range []string{
		"http://127.0.0.1:8080/", "https://[::1]/", "http://localhost/",
		"http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/",
		"http://192.168.1.1/", "http://printer.local/", "file:///etc/passwd",
		"http://user:pass@example.org/",
	} {
		if err := e.browserURL(raw); !errors.Is(err, ErrDenied) && !errors.Is(err, ErrInvalid) {
			t.Errorf("navigation accepted: %s (%v)", raw, err)
		}
	}
	if err := e.browserURL("https://example.org/"); err != nil {
		t.Errorf("public navigation rejected: %v", err)
	}

	// Local automation may opt into loopback, but metadata stays denied.
	local := engine(t, Config{Allow: Permissions{Browser: true}, PreapproveReads: true, AllowLocalhostBrowser: true})
	if err := local.browserURL("http://127.0.0.1:8080/"); err != nil {
		t.Errorf("loopback rejected with AllowLocalhostBrowser: %v", err)
	}
	if err := local.browserURL("http://localhost/"); err != nil {
		t.Errorf("localhost name rejected with AllowLocalhostBrowser: %v", err)
	}
	for _, raw := range []string{"http://169.254.169.254/", "http://10.0.0.1/"} {
		if err := local.browserURL(raw); !errors.Is(err, ErrDenied) {
			t.Errorf("non-loopback private host accepted: %s (%v)", raw, err)
		}
	}
}

func TestBrowserAutomationAndDataExtraction(t *testing.T) {
	if _, err := findBrowserBinary(); err != nil {
		t.Skip("no Chrome/Chromium binary available:", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html>
<head><title>测试系统</title></head>
<body>
  <h1>自动化测试页</h1>
  <input id="kw" placeholder="输入名称" />
  <button id="go">提交</button>
  <div id="result"></div>
  <table id="items">
    <tr><td>苹果</td><td>10</td></tr>
    <tr><td>香蕉</td><td>20</td></tr>
  </table>
  <script>
    document.getElementById('go').addEventListener('click', () => {
      const v = document.getElementById('kw').value;
      console.error('demo-error-check');
      setTimeout(() => {
        document.getElementById('result').textContent = '已收到: ' + v;
      }, 150);
    });
  </script>
</body>
</html>`))
	}))
	defer srv.Close()

	e := engine(t, Config{Allow: Permissions{Browser: true}, PreapproveReads: true, Timeout: 20 * time.Second, AllowLocalhostBrowser: true})
	defer e.Close()
	s := scope()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// 1. open (requires approval)
	approvals := 0
	onApprove := func(a Approval) {
		approvals++
		approve(t, e)(a)
	}
	res, err := e.Execute(ctx, s, Call{Kind: Browser, Action: "open", URL: srv.URL}, onApprove)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !strings.Contains(res.Text, "测试系统") || !strings.Contains(res.Text, "#go") {
		t.Fatalf("unexpected open output: %s", res.Text)
	}
	if approvals != 1 {
		t.Fatalf("want 1 approval for open, got %d", approvals)
	}

	// 2. type + click (require approval)
	if _, err := e.Execute(ctx, s, Call{Kind: Browser, Action: "type", Selector: "#kw", Value: "Xuan"}, onApprove); err != nil {
		t.Fatalf("type: %v", err)
	}
	if _, err := e.Execute(ctx, s, Call{Kind: Browser, Action: "click", Selector: "text=提交"}, onApprove); err != nil {
		t.Fatalf("click: %v", err)
	}
	if approvals != 3 {
		t.Fatalf("want 3 approvals after type+click, got %d", approvals)
	}

	// 3. wait + read (pre-approved read-only actions)
	res, err = e.Execute(ctx, s, Call{Kind: Browser, Action: "wait", Value: "已收到: Xuan"}, onApprove)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if !strings.Contains(res.Text, "已收到: Xuan") {
		t.Fatalf("wait output missing expected text: %s", res.Text)
	}
	res, err = e.Execute(ctx, s, Call{Kind: Browser, Action: "read", Selector: "#result"}, onApprove)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(res.Text, "已收到: Xuan") {
		t.Fatalf("read output missing expected text: %s", res.Text)
	}
	if approvals != 3 {
		t.Fatalf("wait/read should be pre-approved, got %d approvals", approvals)
	}

	// 4. eval for structured data extraction (requires approval)
	res, err = e.Execute(ctx, s, Call{
		Kind:   Browser,
		Action: "eval",
		Value:  `Array.from(document.querySelectorAll('#items tr')).map(r => ({name: r.cells[0].textContent, count: Number(r.cells[1].textContent)}))`,
	}, onApprove)
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	if !strings.Contains(res.Text, `"苹果"`) || !strings.Contains(res.Text, `20`) {
		t.Fatalf("unexpected eval output: %s", res.Text)
	}
	if approvals != 4 {
		t.Fatalf("want 4 approvals after eval, got %d", approvals)
	}

	// 5. CloseTask cleans up the session
	e.CloseTask(s.TaskID)
	e.browserMu.Lock()
	remaining := len(e.browsers)
	e.browserMu.Unlock()
	if remaining != 0 {
		t.Fatalf("want 0 remaining browsers, got %d", remaining)
	}
}

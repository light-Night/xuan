package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

type browserSession struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	userDir string
	cdp     *cdpConn
}

func (b *browserSession) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cdp != nil {
		_ = b.cdp.Close()
		b.cdp = nil
	}
	if b.cmd != nil && b.cmd.Process != nil {
		_ = syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL)
		_ = b.cmd.Wait()
		b.cmd = nil
	}
	if b.userDir != "" {
		_ = os.RemoveAll(b.userDir)
		b.userDir = ""
	}
}

func findBrowserBinary() (string, error) {
	if env := strings.TrimSpace(os.Getenv("XUAN_BROWSER_BIN")); env != "" {
		if info, err := os.Stat(env); err == nil && !info.IsDir() {
			return env, nil
		}
		return "", fmt.Errorf("browser binary not found: %s", env)
	}
	if runtime.GOOS == "darwin" {
		candidates := []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		}
		for _, p := range candidates {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p, nil
			}
		}
	}
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser", "chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no Chrome/Chromium browser found")
}

var devtoolsURLRe = regexp.MustCompile(`DevTools listening on (ws://127\.0\.0\.1:(\d+)/\S+)`)

func startBrowser(ctx context.Context) (*browserSession, error) {
	bin, err := findBrowserBinary()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFailed, err)
	}
	userDir, err := os.MkdirTemp("", "xuan-browser-*")
	if err != nil {
		return nil, ErrFailed
	}
	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir=" + userDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-gpu",
		"--disable-extensions",
		"--disable-background-networking",
		"--window-size=1280,800",
		"about:blank",
	}
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(userDir)
		return nil, ErrFailed
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(userDir)
		return nil, fmt.Errorf("%w: start browser: %v", ErrFailed, err)
	}
	sess := &browserSession{cmd: cmd, userDir: userDir}
	ok := false
	defer func() {
		if !ok {
			sess.close()
		}
	}()

	portCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if m := devtoolsURLRe.FindStringSubmatch(sc.Text()); len(m) == 3 {
				select {
				case portCh <- m[2]:
				default:
				}
			}
		}
	}()

	var port string
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case port = <-portCh:
	}

	pageWS, err := waitForPageTarget(ctx, port)
	if err != nil {
		return nil, err
	}
	cdp, err := dialCDP(ctx, pageWS)
	if err != nil {
		return nil, fmt.Errorf("%w: cdp dial: %v", ErrFailed, err)
	}
	sess.cdp = cdp
	if _, err := cdp.call(ctx, "Page.enable", nil); err != nil {
		return nil, err
	}
	if _, err := cdp.call(ctx, "Runtime.enable", nil); err != nil {
		return nil, err
	}
	ok = true
	return sess, nil
}

func waitForPageTarget(ctx context.Context, port string) (string, error) {
	listURL := fmt.Sprintf("http://127.0.0.1:%s/json/list", port)
	httpClient := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if resp, err := httpClient.Do(req); err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&targets)
			resp.Body.Close()
			for _, t := range targets {
				if t.Type == "page" && t.WebSocketDebuggerURL != "" {
					return t.WebSocketDebuggerURL, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

// browserURL validates a navigation target. Unlike a fetched URL, the browser
// resolves names itself and cannot pin the dial, so reject non-public literals
// and local names up front. Loopback stays reachable only when the host enables
// it for local automation; metadata and private hosts always stay denied.
func (e *Engine) browserURL(raw string) error {
	u, err := parseURL(raw)
	if err != nil {
		return err
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLoopback() {
			if e.cfg.AllowLocalhostBrowser {
				return nil
			}
			return ErrDenied
		}
		if !publicIP(ip) {
			return ErrDenied
		}
		return nil
	}
	if localHost(host) {
		if e.cfg.AllowLocalhostBrowser {
			return nil
		}
		return ErrDenied
	}
	return nil
}

func (e *Engine) getBrowser(ctx context.Context, taskID string) (*browserSession, error) {
	e.browserMu.Lock()
	if s, ok := e.browsers[taskID]; ok {
		e.browserMu.Unlock()
		return s, nil
	}
	e.browserMu.Unlock()

	s, err := startBrowser(ctx)
	if err != nil {
		return nil, err
	}
	e.browserMu.Lock()
	if existing, ok := e.browsers[taskID]; ok {
		e.browserMu.Unlock()
		s.close()
		return existing, nil
	}
	e.browsers[taskID] = s
	e.browserMu.Unlock()
	return s, nil
}

// CloseTask releases any browser session owned by taskID.
func (e *Engine) CloseTask(taskID string) {
	e.browserMu.Lock()
	s := e.browsers[taskID]
	delete(e.browsers, taskID)
	e.browserMu.Unlock()
	if s != nil {
		s.close()
	}
}

// Close releases all active browser sessions on the engine.
func (e *Engine) Close() {
	e.browserMu.Lock()
	all := e.browsers
	e.browsers = make(map[string]*browserSession)
	e.browserMu.Unlock()
	for _, s := range all {
		s.close()
	}
}

func (e *Engine) runBrowser(ctx context.Context, s Scope, c Call) (Result, error) {
	sess, err := e.getBrowser(ctx, s.TaskID)
	if err != nil {
		return Result{}, err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.cdp == nil {
		return Result{}, ErrFailed
	}

	switch c.Action {
	case "open":
		if err := e.browserURL(c.URL); err != nil {
			return Result{}, err
		}
		if _, err := sess.cdp.call(ctx, "Page.navigate", map[string]any{"url": c.URL}); err != nil {
			return Result{}, fmt.Errorf("%w: navigate: %v", ErrFailed, err)
		}
		waitReady(ctx, sess.cdp, 8*time.Second)
		return e.readPage(ctx, sess.cdp, "")
	case "read":
		return e.readPage(ctx, sess.cdp, c.Selector)
	case "click":
		if err := browserClick(ctx, sess.cdp, c.Selector); err != nil {
			return Result{}, err
		}
		sleepCtx(ctx, 250*time.Millisecond)
		waitReady(ctx, sess.cdp, 3*time.Second)
		return e.readPage(ctx, sess.cdp, "")
	case "type":
		if err := browserType(ctx, sess.cdp, c.Selector, c.Value); err != nil {
			return Result{}, err
		}
		return Result{Text: fmt.Sprintf("Typed into %s.", c.Selector), Untrusted: true}, nil
	case "press":
		if c.Selector != "" {
			_ = browserFocus(ctx, sess.cdp, c.Selector)
		}
		if err := browserPress(ctx, sess.cdp, c.Value); err != nil {
			return Result{}, err
		}
		sleepCtx(ctx, 200*time.Millisecond)
		return e.readPage(ctx, sess.cdp, "")
	case "wait":
		if err := browserWait(ctx, sess.cdp, c.Selector, c.Value, 10*time.Second); err != nil {
			return Result{}, err
		}
		return e.readPage(ctx, sess.cdp, "")
	case "eval":
		val, err := evalJS(ctx, sess.cdp, c.Value)
		if err != nil {
			return Result{}, err
		}
		out := formatEvalValue(val, int(e.cfg.MaxBytes))
		return Result{Text: out, Untrusted: true}, nil
	default:
		return Result{}, ErrInvalid
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func waitReady(ctx context.Context, cdp *cdpConn, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		val, err := evalJS(ctx, cdp, `document.readyState`)
		if err == nil {
			if s, ok := val.(string); ok && s == "complete" {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		sleepCtx(ctx, 100*time.Millisecond)
	}
}

func evalJS(ctx context.Context, cdp *cdpConn, expr string) (any, error) {
	raw, err := cdp.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFailed, err)
	}
	var resp struct {
		Result struct {
			Type        string `json:"type"`
			Value       any    `json:"value"`
			Description string `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, ErrFailed
	}
	if resp.ExceptionDetails != nil {
		msg := resp.ExceptionDetails.Exception.Description
		if msg == "" {
			msg = resp.ExceptionDetails.Text
		}
		return nil, fmt.Errorf("%w: js error: %s", ErrFailed, msg)
	}
	if resp.Result.Value != nil {
		return resp.Result.Value, nil
	}
	if resp.Result.Type == "undefined" {
		return nil, nil
	}
	return resp.Result.Description, nil
}

func formatEvalValue(v any, maxBytes int) string {
	if v == nil {
		return "null"
	}
	var s string
	if str, ok := v.(string); ok {
		s = str
	} else {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			s = fmt.Sprint(v)
		} else {
			s = string(b)
		}
	}
	if maxBytes > 0 && len(s) > maxBytes {
		s = s[:maxBytes] + "\n…(truncated)"
	}
	return s
}

func (e *Engine) readPage(ctx context.Context, cdp *cdpConn, selector string) (Result, error) {
	selJSON, _ := json.Marshal(selector)
	script := fmt.Sprintf(`(() => {
		const sel = %s;
		const root = sel ? document.querySelector(sel) : document.body;
		if (sel && !root) return { error: 'selector not found: ' + sel };
		const clean = s => (s || '').replace(/\s+/g, ' ').trim();
		const cssPath = el => {
			if (el.id) return '#' + CSS.escape(el.id);
			const tid = el.getAttribute('data-testid');
			if (tid) return '[data-testid="' + tid.replace(/"/g, '\\"') + '"]';
			const name = el.getAttribute('name');
			if (name) return el.tagName.toLowerCase() + '[name="' + name.replace(/"/g, '\\"') + '"]';
			const aria = el.getAttribute('aria-label');
			if (aria) return el.tagName.toLowerCase() + '[aria-label="' + aria.replace(/"/g, '\\"') + '"]';
			const parent = el.parentElement;
			if (!parent) return el.tagName.toLowerCase();
			const same = Array.from(parent.children).filter(c => c.tagName === el.tagName);
			const idx = same.indexOf(el) + 1;
			return el.tagName.toLowerCase() + (same.length > 1 ? ':nth-of-type(' + idx + ')' : '');
		};
		const items = [];
		const nodes = (root || document).querySelectorAll('a[href],button,input,textarea,select,[role="button"]');
		for (const el of nodes) {
			if (items.length >= 60) break;
			const rect = el.getBoundingClientRect();
			if (rect.width === 0 && rect.height === 0) continue;
			const tag = el.tagName.toLowerCase();
			const label = clean(el.innerText || el.getAttribute('aria-label') || el.getAttribute('placeholder') || el.value || '');
			items.push({
				tag,
				type: el.getAttribute('type') || undefined,
				selector: cssPath(el),
				text: label.slice(0, 80),
				href: tag === 'a' ? (el.getAttribute('href') || '').slice(0, 120) : undefined,
			});
		}
		const text = (root ? root.innerText : '') || '';
		return {
			url: location.href,
			title: document.title,
			elements: items,
			text: text.trim(),
		};
	})()`, string(selJSON))
	val, err := evalJS(ctx, cdp, script)
	if err != nil {
		return Result{}, err
	}
	m, ok := val.(map[string]any)
	if !ok {
		return Result{}, ErrFailed
	}
	if errMsg, _ := m["error"].(string); errMsg != "" {
		return Result{}, fmt.Errorf("%w: %s", ErrFailed, errMsg)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "URL: %s\nTitle: %s\n", m["url"], m["title"])
	if errs := cdp.drainErrors(); len(errs) > 0 {
		b.WriteString("Console/Page Errors:\n")
		for _, er := range errs {
			fmt.Fprintf(&b, "- %s\n", er)
		}
	}
	if elems, ok := m["elements"].([]any); ok && len(elems) > 0 {
		b.WriteString("\nInteractive Elements:\n")
		for _, raw := range elems {
			el, _ := raw.(map[string]any)
			fmt.Fprintf(&b, "- <%s> %s", el["tag"], el["selector"])
			if t, _ := el["text"].(string); t != "" {
				fmt.Fprintf(&b, " | %q", t)
			}
			if h, _ := el["href"].(string); h != "" {
				fmt.Fprintf(&b, " -> %s", h)
			}
			b.WriteByte('\n')
		}
	}
	if text, _ := m["text"].(string); text != "" {
		b.WriteString("\nPage Text:\n")
		b.WriteString(text)
	}
	out := b.String()
	if max := int(e.cfg.MaxBytes); max > 0 && len(out) > max {
		out = out[:max] + "\n…(truncated)"
	}
	return Result{Text: out, Untrusted: true}, nil
}

const findElementJS = `function findEl(sel) {
	if (sel.startsWith('text=')) {
		const needle = sel.slice(5).trim().toLowerCase();
		const match = list => {
			for (const el of list) {
				const rect = el.getBoundingClientRect();
				if (rect.width === 0 && rect.height === 0) continue;
				const t = (el.innerText || el.value || el.getAttribute('aria-label') || el.getAttribute('placeholder') || '').trim().toLowerCase();
				if (t && t.includes(needle)) return el;
			}
			return null;
		};
		return match(document.querySelectorAll('button,a,[role="button"],input,textarea,select,label,summary')) ||
			match(Array.from(document.querySelectorAll('*')).reverse());
	}
	return document.querySelector(sel);
}`

func browserClick(ctx context.Context, cdp *cdpConn, selector string) error {
	selJSON, _ := json.Marshal(selector)
	script := fmt.Sprintf(`(() => {
		%s
		const el = findEl(%s);
		if (!el) return 'element not found: ' + %s;
		el.scrollIntoView({ block: 'center', inline: 'center' });
		el.click();
		return '';
	})()`, findElementJS, string(selJSON), string(selJSON))
	val, err := evalJS(ctx, cdp, script)
	if err != nil {
		return err
	}
	if msg, _ := val.(string); msg != "" {
		return fmt.Errorf("%w: %s", ErrFailed, msg)
	}
	return nil
}

func browserType(ctx context.Context, cdp *cdpConn, selector, value string) error {
	selJSON, _ := json.Marshal(selector)
	valJSON, _ := json.Marshal(value)
	script := fmt.Sprintf(`(() => {
		%s
		const el = findEl(%s);
		if (!el) return 'element not found: ' + %s;
		el.scrollIntoView({ block: 'center', inline: 'center' });
		el.focus();
		const val = %s;
		if (el.isContentEditable) {
			el.textContent = val;
		} else {
			const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
			const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
			if (setter) setter.call(el, val);
			else el.value = val;
		}
		el.dispatchEvent(new Event('input', { bubbles: true }));
		el.dispatchEvent(new Event('change', { bubbles: true }));
		return '';
	})()`, findElementJS, string(selJSON), string(selJSON), string(valJSON))
	val, err := evalJS(ctx, cdp, script)
	if err != nil {
		return err
	}
	if msg, _ := val.(string); msg != "" {
		return fmt.Errorf("%w: %s", ErrFailed, msg)
	}
	return nil
}

func browserFocus(ctx context.Context, cdp *cdpConn, selector string) error {
	selJSON, _ := json.Marshal(selector)
	_, err := evalJS(ctx, cdp, fmt.Sprintf(`(() => { %s; const el = findEl(%s); if (el) el.focus(); })()`, findElementJS, string(selJSON)))
	return err
}

func browserPress(ctx context.Context, cdp *cdpConn, key string) error {
	if strings.TrimSpace(key) == "" {
		return ErrInvalid
	}
	for _, typ := range []string{"keyDown", "keyUp"} {
		params := map[string]any{"type": typ, "key": key}
		if key == "Enter" {
			params["code"] = "Enter"
			params["windowsVirtualKeyCode"] = 13
			if typ == "keyDown" {
				params["text"] = "\r"
			}
		} else if key == "Escape" {
			params["code"] = "Escape"
			params["windowsVirtualKeyCode"] = 27
		} else if key == "Tab" {
			params["code"] = "Tab"
			params["windowsVirtualKeyCode"] = 9
		}
		if _, err := cdp.call(ctx, "Input.dispatchKeyEvent", params); err != nil {
			return fmt.Errorf("%w: press: %v", ErrFailed, err)
		}
	}
	return nil
}

func browserWait(ctx context.Context, cdp *cdpConn, selector, text string, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	selJSON, _ := json.Marshal(selector)
	txtJSON, _ := json.Marshal(text)
	script := fmt.Sprintf(`(() => {
		const sel = %s, txt = %s;
		if (sel && !document.querySelector(sel)) return false;
		if (txt && !(document.body?.innerText || '').includes(txt)) return false;
		return true;
	})()`, string(selJSON), string(txtJSON))
	for time.Now().Before(deadline) {
		val, err := evalJS(ctx, cdp, script)
		if err == nil {
			if ok, _ := val.(bool); ok {
				return nil
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sleepCtx(ctx, 150*time.Millisecond)
	}
	return fmt.Errorf("%w: timed out waiting for condition", ErrFailed)
}

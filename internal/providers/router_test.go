package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

type lookupFunc func(context.Context, string) (string, error)

func (f lookupFunc) Lookup(ctx context.Context, account string) (string, error) {
	return f(ctx, account)
}

func cloud(kind Kind) Endpoint {
	return Endpoint{ID: "remote", Name: "Cloud", Kind: kind, Model: "example-model", BaseURL: "https://example.org/v1"}
}

func mustRouter(t *testing.T, endpoints []Endpoint, keys KeyStore) *Router {
	t.Helper()
	r, err := New(endpoints, keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.client.CloseIdleConnections)
	return r
}

func TestEndpointContract(t *testing.T) {
	var model Endpoint
	if err := json.Unmarshal([]byte(`{"id":"choice","provider":"openai","model":"gpt","url":"https://Gateway.example:8843/Custom/v1///"}`), &model); err != nil {
		t.Fatal(err)
	}
	if KeychainService != "app.xuan.providers" {
		t.Fatal("Swift Keychain service mismatch")
	}
	keys := lookupFunc(func(_ context.Context, account string) (string, error) {
		if account != "https://Gateway.example:8843/Custom/v1" {
			t.Errorf("wrong Keychain account: %s", account)
		}
		return "", errors.New("sensitive diagnostics")
	})
	r := mustRouter(t, []Endpoint{model}, keys)
	err := r.Stream(t.Context(), chat(), ignore)
	if err != ErrKeychain {
		t.Fatalf("expected sanitized error, got %v", err)
	}
}

func TestRejectInvalidEndpoints(t *testing.T) {
	for _, e := range []Endpoint{
		{ID: "x", Model: "m", Kind: OpenAI, BaseURL: "http://example.org"},
		{ID: "x", Model: "m", Kind: OpenAI, BaseURL: "https://user:pass@example.org"},
		{ID: "x", Model: "m", Kind: Gemini, BaseURL: "https://example.org?key=abc"},
		{ID: "x", Model: "../models/m", Kind: Gemini, BaseURL: "https://example.org"},
		{ID: "x", Model: "m", Kind: Ollama, BaseURL: "https://example.org"},
		{ID: "x", Model: "m", Kind: Ollama, BaseURL: "http://127.0.0.1.example.org:11434"},
		{ID: "x", Model: "m", Kind: Ollama, BaseURL: "http://127.0.0.1:11434/proxy"},
		LocalEndpoint("model:cloud"), LocalEndpoint("model:100b-cloud"),
		{ID: "x", Model: "m", Kind: "unknown", BaseURL: "https://example.org"},
	} {
		if _, err := New([]Endpoint{e}, nil); err != ErrConfig {
			t.Errorf("invalid endpoint accepted: %+v", e)
		}
	}
	if _, err := New([]Endpoint{cloud(Gemini), cloud(Anthropic)}, nil); err != ErrConfig {
		t.Error("duplicate IDs allowed")
	}
}

func TestCapabilityRouting(t *testing.T) {
	local := LocalEndpoint("local")
	local.Capabilities.Tools = false
	all := []Endpoint{local, cloud(Anthropic)}
	r := mustRouter(t, all, nil)
	all[0].Model = "modified"
	for _, test := range []struct {
		req Request
		id  string
		err error
	}{
		{Request{}, "local", nil},
		{Request{ModelID: "remote"}, "remote", nil},
		{Request{ModelID: "bad"}, "", ErrUnavailable},
		{Request{LocalOnly: true, ModelID: "remote"}, "", ErrLocalOnly},
		{Request{Tools: []Tool{{Name: "tool"}}}, "remote", nil},
		{Request{Tools: []Tool{{Name: "tool"}}, LocalOnly: true}, "", ErrCapabilities},
		{Request{Tools: []Tool{{Name: "tool"}}, ModelID: "local"}, "", ErrCapabilities},
		{Request{ContextTokens: DefaultLocalContextTokens + 1, LocalOnly: true}, "", ErrCapabilities},
		{Request{ContextTokens: DefaultCloudContextTokens + 1}, "local", nil},
		{Request{ContextTokens: DefaultLocalContextTokens + 1}, "", ErrCapabilities},
		{Request{ContextTokens: -1}, "", ErrRequest},
	} {
		got, err := r.Route(test.req)
		if err != test.err || got.ID != test.id || got.Model == "modified" || (err == nil && got.Reason == "") {
			t.Errorf("Route(%+v) = %+v, %v", test.req, got, err)
		}
	}
	for _, c := range []Capabilities{
		{Streaming: true, ContextTokens: 4096},
		{Cancellation: true, ContextTokens: 4096},
	} {
		local.Capabilities = c
		r := mustRouter(t, []Endpoint{local}, nil)
		if _, err := r.Route(Request{}); err != ErrCapabilities {
			t.Errorf("routed unsupported model: %+v", c)
		}
	}
}

func TestConsentBindsEndpointScopeAndContents(t *testing.T) {
	keys := lookupFunc(func(context.Context, string) (string, error) {
		t.Fatal("credential read before consent")
		return "", nil
	})
	e := cloud(OpenAI)
	r := mustRouter(t, []Endpoint{e}, keys)
	req := chat()
	req.LocalOnly = true
	if err := r.Stream(t.Context(), req, ignore); err != ErrLocalOnly {
		t.Fatal(err)
	}
	req.LocalOnly = false
	req.Scope = []string{"notes/a.md"}
	s, err := r.Route(req)
	if err != nil || s.ApprovalDigest == "" || s.Scope[0] != req.Scope[0] {
		t.Fatalf("missing approval preview: %+v %v", s, err)
	}
	if err := r.Stream(t.Context(), req, ignore); err != ErrConsent {
		t.Fatal(err)
	}
	req.Approval = s.ApprovalDigest
	e.BaseURL += "/different"
	changed := mustRouter(t, []Endpoint{e}, keys)
	if err := changed.Stream(t.Context(), req, ignore); err != ErrConsent {
		t.Fatal("same model ID at a new endpoint reused consent", err)
	}
	req.Scope[0] = "notes/b.md"
	if err := r.Stream(t.Context(), req, ignore); err != ErrConsent {
		t.Fatal(err)
	}
	req.Scope[0] = "notes/a.md"
	req.Messages[0].Content += " changed"
	if err := r.Stream(t.Context(), req, ignore); err != ErrConsent {
		t.Fatal(err)
	}
	req.Scope = nil
	if err := r.Stream(t.Context(), req, ignore); err != ErrConsent {
		t.Fatal("dropped scope reused stale consent", err)
	}
	req.Approval = ""
	req.Messages = append(req.Messages, Message{Role: "tool", ToolID: "new", Content: "private"})
	if err := r.Stream(t.Context(), req, ignore); err != ErrConsent {
		t.Fatal("unlabelled tool results bypassed consent", err)
	}
}

func TestCredentialsFailClosed(t *testing.T) {
	r := mockRouter(t, OpenAI, func(http.ResponseWriter, *http.Request) {
		t.Error("request sent despite credential error")
	})
	req := chat()
	req.Messages[0].Content = "do not send test-credential"
	if err := r.Stream(t.Context(), req, ignore); err != ErrRequest {
		t.Fatal(err)
	}
	for _, value := range []string{"", "secret\nheader", "Bearer secret"} {
		r.keys = lookupFunc(func(context.Context, string) (string, error) { return value, nil })
		if err := r.Stream(t.Context(), chat(), ignore); err != ErrKeychain {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "darwin" {
		t.Setenv("OPENAI_API_KEY", "not-used")
		r.keys = keychain{}
		if err := r.Stream(t.Context(), chat(), ignore); err != ErrKeychain {
			t.Fatal(err)
		}
	}
}

func TestNoRedirectOrCloudFallback(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	e := LocalEndpoint("local")
	e.BaseURL = source.URL
	r := mustRouter(t, []Endpoint{e, cloud(OpenAI)}, lookupFunc(func(context.Context, string) (string, error) {
		t.Fatal("unexpected cloud fallback")
		return "", nil
	}))
	if err := r.Stream(t.Context(), chat(), ignore); !errors.Is(err, ErrUpstream) || hits.Load() != 0 {
		t.Fatalf("redirected request: %v", err)
	}
}

func TestNoCredentialsInErrors(t *testing.T) {
	for _, body := range []string{"sensitive info", `{"error":"sensitive info"}`, `{"message":{"content":"sensitive info"}}`} {
		err := readEvents(t.Context(), strings.NewReader(body), Ollama, &output{emit: ignore})
		if err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Error("raw or missing error", err)
		}
	}
	var text string
	out := &output{key: "sensitive", emit: func(d Delta) error { text += d.Text; return nil }}
	if err := out.text("echo: sens"); err != nil {
		t.Fatal(err)
	}
	if err := out.text("itive"); err != ErrProtocol || text != "echo: " {
		t.Errorf("credential echoed: %q, %v", text, err)
	}
}

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func chat() Request {
	return Request{Messages: []Message{{Role: "user", Content: "hello"}}}
}

func ignore(Delta) error { return nil }

func mockRouter(t *testing.T, kind Kind, handler http.HandlerFunc) *Router {
	t.Helper()
	e := cloud(kind)
	var srv *httptest.Server
	if kind == Ollama {
		srv = httptest.NewServer(handler)
		e.BaseURL = srv.URL
	} else {
		srv = httptest.NewTLSServer(handler)
		e.BaseURL = srv.URL + "/v1/"
	}
	t.Cleanup(srv.Close)
	r := mustRouter(t, []Endpoint{e}, lookupFunc(func(_ context.Context, account string) (string, error) {
		if kind == Ollama || account != srv.URL+"/v1" {
			t.Errorf("unexpected Keychain lookup %q", account)
		}
		return "test-credential", nil
	}))
	// Trust just the httptest server. Keep the production redirect policy.
	r.client.Transport = srv.Client().Transport
	return r
}

func TestProtocols(t *testing.T) {
	for _, tc := range []struct {
		kind         Kind
		url          string
		header       string
		value        string
		schema       string
		historyToken string
		stream       string
	}{
		{Ollama, "/api/chat", "Authorization", "", `"parameters"`, `"tool_name":"read"`,
			`{"message":{"content":"你","thinking":"private"},"done":false}
{"message":{"content":"好","tool_calls":[{"function":{"name":"read","arguments":{"x":1}}}]},"done":false}
{"done":true}`},
		{OpenAI, "/v1/chat/completions", "Authorization", "Bearer test-credential", `"parameters"`, `"tool_call_id":"call1"`,
			`: comment
data: {"choices":[{"delta":{"content":"你"}}]}

data: {"choices":[{"delta":{"content":"好","tool_calls":[{"index":0,"id":"call1","function":{"name":"read","arguments":"{\"x\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`},
		{Anthropic, "/v1/messages", "x-api-key", "test-credential", `"input_schema"`, `"tool_use_id":"tool1"`,
			`event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"你"}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"好"}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tool1","name":"read","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_stop"}

`},
		{Gemini, "/v1/models/example-model:streamGenerateContent?alt=sse", "x-goog-api-key", "test-credential", `"functionDeclarations"`, `"thoughtSignature":"opaque"`,
			`data: {"candidates":[{"content":{"parts":[{"text":"private","thought":true},{"text":"你"}]}}]}

data: {"candidates":[
data: {"content":{"parts":[{"text":"好"},{"thoughtSignature":"opaque","functionCall":{"name":"read","args":{"x":1}}}]},"finishReason":"STOP"}]}

`},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := mockRouter(t, tc.kind, func(w http.ResponseWriter, request *http.Request) {
				if request.Method != "POST" || request.URL.RequestURI() != tc.url ||
					request.Header.Get(tc.header) != tc.value || request.Header.Get("Content-Type") != "application/json" {
					t.Errorf("wrong request: %v %v %v", request.Method, request.URL, request.Header)
				}
				if tc.kind == Anthropic && request.Header.Get("anthropic-version") != "2023-06-01" {
					t.Error("missing anthropic version")
				}
				data, err := io.ReadAll(request.Body)
				body := string(data)
				if err != nil || !json.Valid(data) || strings.Contains(body, "test-credential") ||
					!strings.Contains(body, tc.schema) || !strings.Contains(body, "hello") || !strings.Contains(body, "helpful") {
					t.Errorf("malformed request: %s %v", body, err)
				}
				if strings.Contains(body, "local-result") && !strings.Contains(body, tc.historyToken) {
					t.Errorf("lost tool metadata: %s", body)
				}
				fmt.Fprint(w, tc.stream)
			})
			req := chat()
			req.Messages = append([]Message{{Role: "system", Content: "helpful"}}, req.Messages...)
			req.Tools = []Tool{{Name: "read", Schema: json.RawMessage(`{"type":"object"}`)}}
			preview, err := r.Route(req)
			if err != nil || (preview.ApprovalDigest == "") != (tc.kind == Ollama) {
				t.Fatalf("wrong schema approval: %+v %v", preview, err)
			}
			req.Approval = preview.ApprovalDigest
			var deltas []string
			var calls []ToolCall
			err = r.Stream(t.Context(), req, func(d Delta) error {
				if d.ToolCall != nil {
					calls = append(calls, *d.ToolCall)
				} else if d.Text != "" {
					deltas = append(deltas, d.Text)
				}
				return nil
			})
			if err != nil || strings.Join(deltas, ",") != "你,好" || len(calls) != 1 ||
				calls[0].Name != "read" || calls[0].ID == "" || string(calls[0].Arguments) != `{"x":1}` {
				t.Fatalf("stream: %v %v %v", deltas, calls, err)
			}
			req.Messages = append(req.Messages,
				Message{Role: "assistant", Content: "你好", ToolCalls: calls},
				Message{Role: "tool", ToolID: calls[0].ID, Content: "local-result"})
			sel, err := r.Route(req)
			if err != nil || (sel.ApprovalDigest == "") != (tc.kind == Ollama) {
				t.Fatalf("wrong approval: %+v %v", sel, err)
			}
			req.Approval = sel.ApprovalDigest
			if err := r.Stream(t.Context(), req, ignore); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStreamingCancellation(t *testing.T) {
	for _, kind := range []Kind{Ollama, OpenAI, Anthropic, Gemini} {
		t.Run(string(kind), func(t *testing.T) {
			disconnected := make(chan struct{})
			r := mockRouter(t, kind, func(w http.ResponseWriter, req *http.Request) {
				io.Copy(io.Discard, req.Body)
				switch kind {
				case Ollama:
					fmt.Fprintln(w, `{"message":{"content":"first"}}`)
				case OpenAI:
					fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"first"}}]}`+"\n\n")
				case Anthropic:
					fmt.Fprint(w, "data: "+`{"type":"content_block_delta","delta":{"type":"text_delta","text":"first"}}`+"\n\n")
				case Gemini:
					fmt.Fprint(w, "data: "+`{"candidates":[{"content":{"parts":[{"text":"first"}]}}]}`+"\n\n")
				}
				w.(http.Flusher).Flush()
				select {
				case <-req.Context().Done():
					close(disconnected)
				case <-time.After(4 * time.Second):
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err := r.Stream(ctx, chat(), func(d Delta) error {
				// A trailing key prefix may be buffered until the next frame.
				if d.Text == "" || !strings.HasPrefix("first", d.Text) {
					t.Errorf("first delta: %+v", d)
				}
				cancel()
				return nil
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			select {
			case <-disconnected:
			case <-time.After(2 * time.Second):
				t.Fatal("cancel did not close stream")
			}
		})
	}
}

func TestDeadlineAndCallback(t *testing.T) {
	r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		fmt.Fprintln(w, `{"message":{"content":"first"}}`)
		w.(http.Flusher).Flush()
		select {
		case <-req.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := r.Stream(ctx, chat(), ignore); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	stop := errors.New("caller aborted")
	if err := r.Stream(t.Context(), chat(), func(Delta) error { return stop }); err != stop {
		t.Fatal(err)
	}
}

func TestOllamaProtocolReasonsAndEncodedArguments(t *testing.T) {
	const call = `{"id":"private-id","function":{"name":"read","arguments":"{\"path\":\"secret.md\"}"}}`
	const prefix = `{"message":{"tool_calls":[`
	const end = `]},"done":true}`
	for _, tc := range []struct {
		body string
		want protocolFault
	}{
		{`{"done":"secret"}`, badFrame},
		{prefix + call + `]}}`, missingDone},
		{prefix + call + `,` + call + end, badToolID},
		{prefix + call + `,{"function":{"name":"secret","arguments":{}}}` + end, undeclaredTool},
		{prefix + `{"function":{"name":"read","arguments":"{\"path\":\"secret\""}}` + end, badToolArgs},
		{prefix + `{"function":{"name":"read","arguments":"[]"}}` + end, badToolArgs},
		{prefix + `{"function":{"name":"read","arguments":null}}` + end, badToolArgs},
		{prefix + strings.Repeat(call+",", 128) + call + end, toolLimit},
		{strings.Repeat("x", maxEvent+1), outputLimit},
	} {
		out := &output{tools: []Tool{{Name: "read"}}, emit: func(Delta) error {
			t.Fatal("emitted a call before validating the entire stream")
			return nil
		}}
		err := readEvents(t.Context(), strings.NewReader(tc.body), Ollama, out)
		if !errors.Is(err, ErrProtocol) || !errors.Is(err, tc.want) ||
			SafeProtocolError(fmt.Errorf("secret: %w", err)) != tc.want.Error() {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
	var calls []ToolCall
	out := &output{tools: []Tool{{Name: "read"}}, emit: func(d Delta) error {
		calls = append(calls, *d.ToolCall)
		return nil
	}}
	err := readEvents(t.Context(), strings.NewReader(prefix+call+end), Ollama, out)
	if err != nil || len(calls) != 1 || string(calls[0].Arguments) != `{"path":"secret.md"}` {
		t.Fatal("did not normalize encoded arguments", err)
	}
}

func TestInvalidStreamsNeverEmitTools(t *testing.T) {
	for _, tc := range []struct {
		kind Kind
		body string
	}{
		{Ollama, `{"message":{"tool_calls":[{"function":{"name":"read","arguments":{}}}]}}`},
		{Ollama, `{"message":{"tool_calls":[{"function":{"name":"unknown","arguments":{}}}]},"done":true}`},
		{OpenAI, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"{"}}]}}]}` + "\n\ndata: [DONE]\n\n"},
		{Anthropic, "data: {\"type\":\"error\"}\n\n"},
		{Gemini, "data: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n"},
	} {
		out := &output{tools: []Tool{{Name: "read"}}, emit: func(Delta) error {
			t.Fatal("invalid stream emitted a tool")
			return nil
		}}
		if err := readEvents(t.Context(), strings.NewReader(tc.body), tc.kind, out); err == nil {
			t.Errorf("%s invalid stream accepted", tc.kind)
		}
	}
}

func TestTokenUsageExtractionAllProviders(t *testing.T) {
	for _, tc := range []struct {
		kind                               Kind
		stream                             string
		wantPrompt, wantComp, wantTotal    int
		expectStreamOptionsInRequestBody   bool
	}{
		{
			kind: Ollama,
			stream: `{"message":{"content":"hi"},"done":false}
{"done":true,"prompt_eval_count":120,"eval_count":35}` + "\n",
			wantPrompt: 120, wantComp: 35, wantTotal: 155,
		},
		{
			kind: OpenAI,
			stream: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":200,\"completion_tokens\":50,\"total_tokens\":250}}\n\n" +
				"data: [DONE]\n\n",
			wantPrompt: 200, wantComp: 50, wantTotal: 250,
			expectStreamOptionsInRequestBody: true,
		},
		{
			kind: Anthropic,
			stream: "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":300,\"cache_read_input_tokens\":40,\"output_tokens\":1}}}\n\n" +
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":60}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			wantPrompt: 340, wantComp: 60, wantTotal: 400,
		},
		{
			kind: Gemini,
			stream: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":90,\"candidatesTokenCount\":10,\"totalTokenCount\":100}}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"!\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":90,\"candidatesTokenCount\":25,\"thoughtsTokenCount\":5,\"totalTokenCount\":120}}\n\n",
			wantPrompt: 90, wantComp: 30, wantTotal: 120,
		},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := mockRouter(t, tc.kind, func(w http.ResponseWriter, req *http.Request) {
				body, _ := io.ReadAll(req.Body)
				if tc.expectStreamOptionsInRequestBody && !strings.Contains(string(body), `"include_usage":true`) {
					t.Errorf("missing stream_options.include_usage: %s", body)
				}
				fmt.Fprint(w, tc.stream)
			})
			var got *Usage
			err := r.Stream(t.Context(), chat(), func(d Delta) error {
				if d.Usage != nil {
					u := *d.Usage
					got = &u
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got.PromptTokens != tc.wantPrompt || got.CompletionTokens != tc.wantComp || got.TotalTokens != tc.wantTotal {
				t.Fatalf("got usage %+v, want prompt=%d comp=%d total=%d", got, tc.wantPrompt, tc.wantComp, tc.wantTotal)
			}
		})
	}
}

func TestIdleLimitAllowsSlowStreamsButNotSilence(t *testing.T) {
	const idle = 300 * time.Millisecond
	for _, tc := range []struct {
		name   string
		frames int
		want   error
	}{{"slow", 8, nil}, {"silent after start", 1, context.DeadlineExceeded}, {"no response", 0, context.DeadlineExceeded}} {
		t.Run(tc.name, func(t *testing.T) {
			r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
				io.Copy(io.Discard, req.Body)
				for range tc.frames {
					fmt.Fprintln(w, `{"message":{"content":"x"},"done":false}`)
					w.(http.Flusher).Flush()
					time.Sleep(idle / 4)
				}
				if tc.want != nil {
					<-req.Context().Done()
					return
				}
				fmt.Fprintln(w, `{"done":true}`)
			})
			r.idle = idle
			if err := r.Stream(t.Context(), chat(), ignore); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
		})
	}
}

func TestRetryOption(t *testing.T) {
	e := cloud(OpenAI)
	r, err := New([]Endpoint{e}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.retries != defaultRetries || r.backoff != defaultBackoff {
		t.Fatalf("defaults: retries=%d backoff=%v", r.retries, r.backoff)
	}
	r, err = New([]Endpoint{e}, nil, WithRetry(0, 10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if r.retries != 0 || r.backoff != 10*time.Millisecond {
		t.Fatalf("override: retries=%d backoff=%v", r.retries, r.backoff)
	}
	// Negative retries and non-positive backoff keep the corresponding default.
	r, err = New([]Endpoint{e}, nil, WithRetry(-1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if r.retries != defaultRetries || r.backoff != defaultBackoff {
		t.Fatalf("defaults not kept: retries=%d backoff=%v", r.retries, r.backoff)
	}
}

func TestStreamRetriesTransientBeforeOutput(t *testing.T) {
	var hits atomic.Int32
	r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		if n := hits.Add(1); n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, `{"message":{"content":"ok"},"done":true}`)
	})
	r.backoff = time.Millisecond
	var got string
	if err := r.Stream(t.Context(), chat(), func(d Delta) error { got += d.Text; return nil }); err != nil {
		t.Fatal(err)
	}
	if got != "ok" || hits.Load() != 3 {
		t.Fatalf("got %q after %d attempts", got, hits.Load())
	}
}

func TestStreamRetriesRateLimit(t *testing.T) {
	var hits atomic.Int32
	r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprintln(w, `{"message":{"content":"ok"},"done":true}`)
	})
	r.backoff = time.Millisecond
	if err := r.Stream(t.Context(), chat(), ignore); err != nil || hits.Load() != 2 {
		t.Fatalf("err=%v attempts=%d", err, hits.Load())
	}
}

func TestStreamDoesNotRetryPermanentStatus(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var hits atomic.Int32
			r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
				io.Copy(io.Discard, req.Body)
				hits.Add(1)
				w.WriteHeader(code)
			})
			r.backoff = time.Millisecond
			err := r.Stream(t.Context(), chat(), ignore)
			var status statusError
			if !errors.As(err, &status) || int(status) != code || hits.Load() != 1 {
				t.Fatalf("code %d: err=%v attempts=%d", code, err, hits.Load())
			}
		})
	}
}

func TestStreamDoesNotRetryProtocolFaults(t *testing.T) {
	var hits atomic.Int32
	r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		hits.Add(1)
		// Malformed frame: fails before any delta is emitted.
		fmt.Fprintln(w, `{"done":"secret"}`)
	})
	r.backoff = time.Millisecond
	if err := r.Stream(t.Context(), chat(), ignore); !errors.Is(err, ErrProtocol) || hits.Load() != 1 {
		t.Fatalf("err=%v attempts=%d", err, hits.Load())
	}
}

func TestStreamDoesNotRetryAfterEmit(t *testing.T) {
	var hits atomic.Int32
	r := mockRouter(t, Ollama, func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		hits.Add(1)
		fmt.Fprintln(w, `{"message":{"content":"partial"},"done":false}`)
		w.(http.Flusher).Flush()
		// Drop the connection without the stream's completion marker: a
		// retryable transport failure that must not replay the prompt.
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		conn.Close()
	})
	r.backoff = time.Millisecond
	if err := r.Stream(t.Context(), chat(), ignore); err == nil || hits.Load() != 1 {
		t.Fatalf("err=%v attempts=%d", err, hits.Load())
	}
}

func TestThinkingEmittedAcrossProviders(t *testing.T) {
	cases := []struct {
		name string
		kind Kind
		body string
		want string
	}{
		{"ollama", Ollama, `{"message":{"thinking":"step 1","content":"ans"},"done":true}` + "\n", "step 1"},
		{"openai", OpenAI, "data: " + `{"choices":[{"index":0,"delta":{"reasoning_content":"step 2","content":"ans"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n", "step 2"},
		{"anthropic", Anthropic, "data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 3"}}` + "\n\ndata: " + `{"type":"message_stop"}` + "\n\n", "step 3"},
		{"gemini", Gemini, "data: " + `{"candidates":[{"index":0,"finishReason":"STOP","content":{"parts":[{"text":"step 4","thought":true},{"text":"ans"}]}}]}` + "\n\n", "step 4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := mockRouter(t, tc.kind, func(w http.ResponseWriter, req *http.Request) {
				io.Copy(io.Discard, req.Body)
				io.WriteString(w, tc.body)
			})
			var got string
			if err := r.Stream(t.Context(), chat(), func(d Delta) error {
				got += d.Thought
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

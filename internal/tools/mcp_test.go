package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRegisteredMCP(t *testing.T) {
	var posts atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid MCP request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Method != "initialize" && (r.Header.Get("Mcp-Session-Id") != "session" || r.Header.Get("MCP-Protocol-Version") != "2025-06-18") {
			t.Error("missing MCP headers")
		}
		posts.Add(1)
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "session")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			if req.Params.Name != "lookup" {
				t.Error("unexpected MCP tool")
			}
			if string(req.Params.Arguments) == `{"stop":true}` {
				cancel()
				<-r.Context().Done()
				return
			}
			if string(req.Params.Arguments) != `{"key":"value"}` {
				t.Error("arguments mutated")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\n")
			fmt.Fprint(w, `data: {"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"found"}]}}`+"\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			t.Errorf("unknown RPC: %s", req.Method)
		}
	}))
	defer srv.Close()
	cfg := Config{Allow: all(), Servers: map[string]Server{"db": {URL: srv.URL, Tools: []string{"lookup"}}}}
	e := engine(t, cfg)
	cfg.Servers["db"].Tools[0] = "unregistered"
	call := Call{Kind: MCP, Server: "db", Name: "lookup", Arguments: json.RawMessage(`{"key":"value"}`)}
	for _, c := range []Call{
		{Kind: MCP, Server: "db", Name: "unregistered", Arguments: call.Arguments},
		{Kind: MCP, Server: "other", Name: "lookup", Arguments: call.Arguments},
		{Kind: MCP, Server: "db", Name: "lookup", Arguments: json.RawMessage(`[]`)},
	} {
		if _, err := e.Execute(ctx, scope(), c, func(Approval) { t.Fatal("offered invalid tool") }); err == nil {
			t.Fatal("unregistered MCP or invalid input")
		}
	}
	res, err := e.Execute(ctx, scope(), call, func(a Approval) {
		if a.Target != srv.URL+" lookup" || a.Detail != string(call.Arguments) || posts.Load() != 0 {
			t.Fatalf("bad approval: %+v", a)
		}
		call.Arguments[0] = '!'
		a.Call.Arguments[1] = '!'
		approve(t, e)(a)
	})
	if err != nil || !res.Untrusted || !strings.Contains(res.Text, "found") || posts.Load() != 3 {
		t.Fatalf("result %+v, %v, %d requests", res, err, posts.Load())
	}
	call.Arguments = json.RawMessage(`{"stop":true}`)
	res, err = e.Execute(ctx, scope(), call, approve(t, e))
	if !errors.Is(err, context.Canceled) || !res.Unknown || posts.Load() != 6 {
		t.Fatalf("MCP cancellation: %+v %v", res, err)
	}
}

func TestRPCResponseChecks(t *testing.T) {
	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"result":{}}`,
		`{"jsonrpc":"2.0","id":2,"error":{}}`,
		`{"jsonrpc":"2.0","id":2}`,
	} {
		if _, err := rpcResult([]byte(msg), 2); !errors.Is(err, ErrFailed) {
			t.Errorf("accepted %s", msg)
		}
	}
	if _, err := streamResult(strings.NewReader(strings.Repeat("x", 100)), 2, 32); !errors.Is(err, ErrLimit) {
		t.Fatalf("SSE size cap: %v", err)
	}
}

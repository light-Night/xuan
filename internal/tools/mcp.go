package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
)

func validateArguments(args json.RawMessage, limit int64) error {
	if int64(len(args)) > limit {
		return ErrLimit
	}
	if !validText(string(args)) || !json.Valid(args) || bytes.TrimSpace(args)[0] != '{' {
		return ErrInvalid
	}
	return nil
}

// Each invocation negotiates its own Streamable HTTP session. The caller
// cannot supply session headers, choose RPC methods or follow redirects.
type mcpSession struct {
	url, version, id string
	http             *http.Client
	limit            int64
	scope            Scope
}

func (e *Engine) callMCP(ctx context.Context, s Scope, c Call) (Result, error) {
	m := mcpSession{
		url: e.cfg.Servers[c.Server].URL, http: client(s, false), limit: e.cfg.MaxBytes, scope: s,
	}
	result, err := m.post(ctx, 1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": struct{}{},
		"clientInfo": map[string]string{"name": "xuan", "version": "1"},
	})
	if err != nil {
		return Result{}, err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(result, &init) != nil || init.Capabilities.Tools == nil {
		return Result{}, ErrFailed
	}
	switch init.ProtocolVersion {
	case "2025-06-18", "2025-03-26":
		m.version = init.ProtocolVersion
	default:
		return Result{}, ErrFailed
	}
	if _, err := m.post(ctx, 0, "notifications/initialized", nil); err != nil {
		return Result{}, err
	}
	result, err = m.post(ctx, 2, "tools/call", map[string]any{
		"name": c.Name, "arguments": c.Arguments,
	})
	if err != nil {
		return Result{Unknown: true}, err
	}
	var response struct {
		IsError bool              `json:"isError"`
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(result, &response) != nil || response.IsError || response.Content == nil {
		return Result{Unknown: true}, ErrFailed
	}
	return Result{Text: string(result), Untrusted: true}, nil
}

func (m *mcpSession) post(ctx context.Context, id int, method string, params any) (json.RawMessage, error) {
	if err := m.scope.check(ctx); err != nil {
		return nil, err
	}
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != 0 {
		msg["id"], msg["params"] = id, params
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url, bytes.NewReader(body))
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if m.version != "" {
		req.Header.Set("MCP-Protocol-Version", m.version)
		if m.id != "" {
			req.Header.Set("Mcp-Session-Id", m.id)
		}
	}
	resp, err := request(m.http, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if id == 0 {
		return nil, nil
	}
	if id == 1 {
		m.id = resp.Header.Get("Mcp-Session-Id")
	}
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var result json.RawMessage
	switch typ {
	case "application/json":
		text, readErr := readBounded(resp.Body, m.limit)
		result, err = rpcResult([]byte(text), id)
		if readErr != nil {
			err = readErr
		} else if result == nil {
			err = ErrFailed
		}
	case "text/event-stream":
		result, err = streamResult(resp.Body, id, m.limit)
	default:
		err = ErrInvalid
	}
	if authErr := m.scope.check(ctx); authErr != nil {
		return nil, authErr
	}
	return result, err
}

func rpcResult(msg []byte, id int) (json.RawMessage, error) {
	var reply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Method  string          `json:"method"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(msg, &reply) != nil || reply.JSONRPC != "2.0" {
		return nil, ErrFailed
	}
	if reply.Method != "" && reply.ID == 0 {
		return nil, nil // notification, never an instruction
	}
	if reply.ID != id || reply.Error != nil || reply.Result == nil {
		return nil, ErrFailed
	}
	return reply.Result, nil
}

// Stop as soon as the matching result arrives, even on a persistent stream.
func streamResult(r io.Reader, id int, limit int64) (json.RawMessage, error) {
	input := &io.LimitedReader{R: r, N: limit + 1}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(nil, int(limit)+1)
	var data strings.Builder
	for scanner.Scan() {
		if input.N == 0 {
			return nil, ErrLimit
		}
		line := scanner.Text()
		if text, ok := strings.CutPrefix(line, "data:"); ok {
			data.WriteString(strings.TrimPrefix(text, " "))
			data.WriteByte('\n')
		}
		if line == "" && data.Len() > 0 {
			result, err := rpcResult([]byte(data.String()), id)
			if err != nil || result != nil {
				return result, err
			}
			data.Reset()
		}
	}
	if input.N == 0 {
		return nil, ErrLimit
	}
	return nil, ErrFailed
}

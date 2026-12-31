package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Embedder computes local text embeddings through a loopback Ollama server.
// Cloud embedding is never used, so a prompt never leaves the machine.
type Embedder struct {
	baseURL string
	model   string
	client  *http.Client
}

// A single request must stay small enough to bound memory and latency.
const maxEmbedTexts = 512

// NewEmbedder validates a loopback base URL and a nonempty model name.
func NewEmbedder(baseURL, model string) (*Embedder, error) {
	baseURL = strings.TrimRight(baseURL, "/")
	u, err := url.Parse(baseURL)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Path != "" ||
		strings.TrimSpace(model) == "" || strings.ContainsAny(baseURL, "?#\\ \t\r\n") {
		return nil, ErrConfig
	}
	if (u.Scheme != "http" && u.Scheme != "https") || !net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, ErrConfig
	}
	return &Embedder{baseURL: baseURL, model: model, client: &http.Client{
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout: 15 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Model reports the embedding model name so indexes can detect a change.
func (e *Embedder) Model() string { return e.model }

// Embed returns one vector per input text, preserving order. Ollama returns
// L2-normalized vectors, but callers must not rely on that.
func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if len(texts) > maxEmbedTexts {
		return nil, ErrRequest
	}
	body, err := json.Marshal(object{"model": e.model, "input": texts})
	if err != nil {
		return nil, ErrRequest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, ErrRequest
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, ErrUnavailable
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	// A large model response must still be bounded, and the shape checked, so a
	// partial or malformed reply never becomes a usable vector.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&out); err != nil ||
		len(out.Embeddings) != len(texts) {
		return nil, ErrProtocol
	}
	for _, vec := range out.Embeddings {
		if len(vec) == 0 {
			return nil, ErrProtocol
		}
	}
	return out.Embeddings, nil
}

package providers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Router struct {
	endpoints []Endpoint
	keys      KeyStore
	client    *http.Client
	idle      time.Duration
	retries   int
	backoff   time.Duration
}

// A local model may load, or buffer a long tool call, without sending
// anything. Bound the silence, not the total length of an answer.
const streamIdle = 10 * time.Minute

// Transient failures observed before any output are retried on the same
// endpoint. Nothing is ever replayed to another model, and nothing is retried
// once a delta has reached the caller.
const (
	defaultRetries = 2
	defaultBackoff = 200 * time.Millisecond
	maxBackoff     = 5 * time.Second
)

// Option customizes a Router at construction time.
type Option func(*Router)

// WithRetry overrides the retry budget. A negative retries or non-positive
// backoff keeps the corresponding default.
func WithRetry(retries int, backoff time.Duration) Option {
	return func(r *Router) {
		if retries >= 0 {
			r.retries = retries
		}
		if backoff > 0 {
			r.backoff = backoff
		}
	}
}

const (
	DefaultLocalContextTokens = 262144
	DefaultCloudContextTokens = 128000
)

func DefaultContextTokens(kind Kind) int {
	if kind == Ollama {
		return DefaultLocalContextTokens
	}
	return DefaultCloudContextTokens
}

func LocalEndpoint(model string) Endpoint {
	return Endpoint{ID: model, Name: model, Kind: Ollama, Model: model,
		BaseURL: "http://127.0.0.1:11434", Capabilities: defaultCapabilities(Ollama)}
}

// Zero-valued metadata selects the baseline supported by the configured
// models. Set explicit per-model limits for smaller or text-only models.
func defaultCapabilities(kind Kind) Capabilities {
	return Capabilities{Streaming: true, Cancellation: true, Tools: true, ContextTokens: DefaultContextTokens(kind)}
}

// New takes a snapshot. Order gives priority for automatic selection.
func New(endpoints []Endpoint, keys KeyStore, opts ...Option) (*Router, error) {
	if keys == nil {
		keys = keychain{}
	}
	models := append([]Endpoint(nil), endpoints...)
	seen := make(map[string]bool)
	for i := range models {
		e := &models[i]
		e.BaseURL = strings.TrimRight(e.BaseURL, "/")
		if e.Capabilities == (Capabilities{}) {
			e.Capabilities = defaultCapabilities(e.Kind)
		}
		if seen[e.ID] || !validEndpoint(*e) {
			return nil, ErrConfig
		}
		seen[e.ID] = true
	}
	// Neither an environment proxy nor a redirect may move a prompt or key
	// to another destination after selection/approval.
	r := &Router{endpoints: models, keys: keys, idle: streamIdle,
		retries: defaultRetries, backoff: defaultBackoff, client: &http.Client{
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
				TLSHandshakeTimeout: 15 * time.Second,
				IdleConnTimeout:     90 * time.Second,
				ForceAttemptHTTP2:   true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}}
	for _, opt := range opts {
		opt(r)
	}
	return r, nil
}

var geminiModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func validEndpoint(e Endpoint) bool {
	u, err := url.Parse(e.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(e.BaseURL, "?#\\ \t\r\n") ||
		strings.TrimSpace(e.ID) == "" || strings.TrimSpace(e.Model) == "" ||
		e.Capabilities.ContextTokens <= 0 {
		return false
	}
	switch e.Kind {
	case Ollama:
		// Local Ollama can proxy requests to its own hosted models.
		return (u.Scheme == "http" || u.Scheme == "https") &&
			net.ParseIP(u.Hostname()).IsLoopback() && u.Path == "" &&
			!strings.Contains(strings.ToLower(e.Model), "cloud")
	case OpenAI, Anthropic:
		return u.Scheme == "https"
	case Gemini:
		return u.Scheme == "https" && geminiModel.MatchString(e.Model)
	default:
		return false
	}
}

// Route can preview an empty conversation while planning. With populated
// messages it also computes the exact approval binding used by Stream.
func (r *Router) Route(req Request) (Selection, error) {
	if req.ContextTokens < 0 {
		return Selection{}, ErrRequest
	}
	needsTools := len(req.Tools) > 0
	scope := append([]string(nil), req.Scope...)
	// Even without explicit labels, tool schemas may contain local paths
	// or registered commands and previous turns may contain local excerpts.
	if len(scope) == 0 && needsTools {
		scope = append(scope, "工具定义及授权范围")
	}
	for _, m := range req.Messages {
		if m.Role == "assistant" && len(scope) == 0 {
			scope = append(scope, "历史对话")
		}
		if m.Role == "tool" {
			scope = append(scope, "工具结果："+m.ToolID)
		}
		if len(m.ToolCalls) > 0 || m.Role == "tool" {
			needsTools = true
		}
	}
	failure := ErrUnavailable
	for _, e := range r.endpoints {
		if req.ModelID != "" && req.ModelID != e.ID {
			continue
		}
		if req.LocalOnly && e.Kind != Ollama {
			if failure == ErrUnavailable {
				failure = ErrLocalOnly
			}
			continue
		}
		c := e.Capabilities
		if !c.Streaming || !c.Cancellation || needsTools && !c.Tools || c.ContextTokens < req.ContextTokens {
			failure = ErrCapabilities
			continue
		}
		s := Selection{Endpoint: e, Reason: "自动选择：首个满足隐私、流式、取消及任务能力要求的模型"}
		if req.ModelID != "" {
			s.Reason = "指定模型满足隐私、流式、取消及任务能力要求"
		}
		if e.Kind != Ollama && len(scope) > 0 {
			s.Scope = scope
			req.Approval = ""
			data, err := json.Marshal(struct {
				Endpoint Endpoint
				Request  Request
			}{e, req})
			if err != nil {
				return Selection{}, ErrRequest
			}
			sum := sha256.Sum256(data)
			s.ApprovalDigest = hex.EncodeToString(sum[:])
		}
		return s, nil
	}
	return Selection{}, failure
}

// MaxContextTokens returns the context window of the candidate endpoint so
// callers can compact older tool outputs before hitting ErrCapabilities.
func (r *Router) MaxContextTokens(modelID string, localOnly bool) int {
	for _, e := range r.endpoints {
		if modelID != "" && modelID != e.ID {
			continue
		}
		if localOnly && e.Kind != Ollama {
			continue
		}
		return e.Capabilities.ContextTokens
	}
	return 0
}

// Package providers routes chat requests to a locally configured model.
package providers

import (
	"context"
	"encoding/json"
	"errors"
)

type Kind string

const (
	Ollama    Kind = "ollama"
	OpenAI    Kind = "openai"
	Anthropic Kind = "anthropic"
	Gemini    Kind = "gemini"

	KeychainService = "app.xuan.providers"
)

var (
	ErrConfig       = errors.New("invalid model configuration")
	ErrRequest      = errors.New("invalid model request")
	ErrUnavailable  = errors.New("model unavailable")
	ErrCapabilities = errors.New("model lacks required capabilities")
	ErrLocalOnly    = errors.New("cloud models disabled in local mode")
	ErrConsent      = errors.New("cloud transfer requires approval")
	ErrKeychain     = errors.New("model credential unavailable in macOS Keychain")
	ErrUpstream     = errors.New("model service request failed")
	ErrProtocol     = errors.New("invalid or incomplete model stream")
)

// Only constant diagnostics may reach durable task and audit records.
type protocolFault string

const (
	badFrame       protocolFault = "invalid_frame"
	missingDone    protocolFault = "missing_done"
	outputLimit    protocolFault = "stream_limit"
	badToolIndex   protocolFault = "tool_index"
	badToolID      protocolFault = "tool_id"
	badToolArgs    protocolFault = "tool_arguments"
	undeclaredTool protocolFault = "tool_not_declared"
	toolLimit      protocolFault = "tool_limit"
)

func (e protocolFault) Unwrap() error { return ErrProtocol }
func (e protocolFault) Error() string { return ErrProtocol.Error() + " [" + string(e) + "]" }

// SafeProtocolError strips any wrapper, which may contain model output.
func SafeProtocolError(err error) string {
	var fault protocolFault
	if errors.As(err, &fault) {
		return fault.Error()
	}
	return ErrProtocol.Error()
}

type Capabilities struct {
	Streaming     bool `json:"streaming"`
	Tools         bool `json:"tools"`
	ContextTokens int  `json:"contextTokens"`
	Cancellation  bool `json:"cancellation"`
}

// Endpoint is a validated routing record, not the browser's edit payload.
// ID is the unique model choice presented to the user. BaseURL includes
// the version prefix for cloud APIs, e.g. https://api.openai.com/v1.
type Endpoint struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Kind         Kind         `json:"provider"`
	BaseURL      string       `json:"url"`
	Model        string       `json:"model"`
	Capabilities Capabilities `json:"capabilities"`
}

// KeyStore reads a generic password by account (canonical cloud BaseURL).
// A nil KeyStore passed to New selects the system Keychain.
type KeyStore interface {
	Lookup(ctx context.Context, account string) (string, error)
}

type Message struct {
	Role      string     `json:"role"` // system, user, assistant or tool
	Content   string     `json:"content"`
	ToolCalls []ToolCall `json:"toolCalls,omitempty"`
	ToolID    string     `json:"toolID,omitempty"` // result references a preceding call
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

type ToolCall struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Arguments        json.RawMessage `json:"arguments"`
	ThoughtSignature string          `json:"thoughtSignature,omitempty"` // Gemini
}

// Request is constructed by the orchestrator, not decoded from public JSON.
// Scope lists local material already included in Messages (paths, memory,
// tool results, etc.). Approval is set only after separate, task-bound consent.
type Request struct {
	ModelID       string // empty chooses the first eligible configured model
	LocalOnly     bool
	ContextTokens int // required context budget, including output
	Messages      []Message
	Tools         []Tool
	Scope         []string
	Approval      string
}

type Selection struct {
	Endpoint
	Reason         string   `json:"reason"`
	Scope          []string `json:"scope,omitempty"`
	ApprovalDigest string   `json:"-"` // nonempty iff cloud transfer needs consent
}

type Usage struct {
	PromptTokens     int `json:"promptTokens"`
	CompletionTokens int `json:"completionTokens"`
	TotalTokens      int `json:"totalTokens"`
}

type Delta struct {
	Text     string
	Thought  string
	ToolCall *ToolCall // complete call only; never executed by this package
	Usage    *Usage    // emitted at stream completion when reported by the model
}

// Emit runs synchronously. Returning an error aborts the stream.
type Emit func(Delta) error

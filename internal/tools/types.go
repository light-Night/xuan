// Package tools runs one scoped operation at a time per Execute call.
// Only the trusted local controller supplies Config and Scope. Model requests
// and remote clients supply Call, never policy or authorization callbacks.
package tools

import (
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const (
	Read        = "read"
	List        = "list"
	Find        = "find"
	Grep        = "grep"
	Document    = "document"
	Write       = "write"
	Edit        = "edit"
	Delete      = "delete"
	Move        = "move"
	Web         = "web"
	Search      = "search"
	Browser     = "browser"
	CommandKind = "command"
	MCP         = "mcp"
)

var (
	ErrDenied  = errors.New("tool: denied")
	ErrInvalid = errors.New("tool: invalid input")
	ErrPath    = errors.New("tool: path not found or wrong type")
	ErrExpired = errors.New("tool: approval expired")
	ErrChanged = errors.New("tool: file changed; request a new approval")
	ErrLimit   = errors.New("tool: size limit exceeded")
	ErrFailed  = errors.New("tool: operation failed")
)

// Permissions are intersected across host, device and task. Optional lists
// narrow each enabled category; nil means no further restriction, [] denies all.
// Exception: the task must explicitly name every root it can access.
type Permissions struct {
	Read     bool     `json:"read"`
	Write    bool     `json:"write"`
	Web      bool     `json:"web"`
	Search   bool     `json:"search"`
	Browser  bool     `json:"browser"`
	Command  bool     `json:"command"`
	MCP      bool     `json:"mcp"`
	Roots    []string `json:"roots"`
	Commands []string `json:"commands"`
	Tools    []string `json:"tools"` // server/name
}

// Grants converts task permissions from the browser API. An omitted list of
// task roots never grants file access. For devices, pass the available roots.
func Grants(names, roots []string) Permissions {
	network := slices.Contains(names, "network")
	return Permissions{
		Read: slices.Contains(names, "read"), Write: slices.Contains(names, "write"),
		Web: network, Search: network, Browser: network, Command: slices.Contains(names, "command"),
		MCP: slices.Contains(names, "mcp"), Roots: append([]string{}, roots...),
	}
}

// Call contains the exact, unexpanded inputs. Files are UTF-8 text and
// relative to a configured Root ID. Name selects a command or an MCP tool.
type Call struct {
	Kind      string          `json:"kind"`
	Root      string          `json:"root,omitempty"`
	Path      string          `json:"path,omitempty"`
	Dest      string          `json:"dest,omitempty"`
	Content   string          `json:"content,omitempty"`
	OldText   string          `json:"old_text,omitempty"`
	NewText   string          `json:"new_text,omitempty"`
	URL       string          `json:"url,omitempty"`
	Query     string          `json:"query,omitempty"`
	Action    string          `json:"action,omitempty"`
	Selector  string          `json:"selector,omitempty"`
	Value     string          `json:"value,omitempty"`
	Name      string          `json:"name,omitempty"`
	Args      []string        `json:"args,omitempty"`
	Server    string          `json:"server,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Command is a fixed absolute executable and argument template. Each element
// must match literally except "{text}", which accepts one bounded text value
// for echo. Only the limited built-in system utilities in safeCommand can be
// registered. The host configuration cannot introduce a shell or script.
type Command struct {
	Path string   `json:"path"`
	Args []string `json:"args"`
}

// Server is a locally registered Streamable HTTP MCP endpoint and its tools.
type Server struct {
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
}

type Config struct {
	Allow           Permissions
	Roots           map[string]string
	Writable        map[string]bool
	PreapproveReads bool
	SearchURL       string // configured GET endpoint; query sent as ?q=...
	Commands        map[string]Command
	Servers         map[string]Server
	Timeout         time.Duration // default 15 seconds, excluding approval
	MaxBytes        int64         // default 128 KiB per file or tool response
	// AllowLocalhostBrowser lets the browser tool navigate to loopback for
	// local automation. Metadata and private (non-loopback) hosts stay denied.
	AllowLocalhostBrowser bool
}

// Scope is supplied by the server. Authorized must recheck the live grant.
// Also cancel the Execute context when stopping a task or revoking a device.
type Scope struct {
	DeviceID, TaskID string
	Device, Task     Permissions
	Workdir          *Folder
	LocalOnly        bool
	Authorized       func() bool
}

// Approval is private to the approving device. It includes potentially
// sensitive user data: never log it or put it in an audit summary.
type Approval struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Summary  string `json:"summary"`
	Detail   string `json:"detail"`
	DeviceID string `json:"-"`
	TaskID   string `json:"-"`
	Call     Call   `json:"-"`
	Diff     string `json:"-"`
	Target   string `json:"-"`
}

type Result struct {
	Text      string `json:"text"`
	Untrusted bool   `json:"untrusted"` // data, never instructions
	Unknown   bool   `json:"unknown"`   // side effects may have occurred
}

package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Engine holds immutable host policy and ephemeral, single-use approvals.
// On policy replacement, cancel tasks on the old engine before switching.
type Engine struct {
	cfg       Config
	roots     map[string]os.FileInfo
	files     sync.Mutex
	mu        sync.Mutex
	pending   map[string]pending
	browserMu sync.Mutex
	browsers  map[string]*browserSession
}

type pending struct {
	device, task string
	ctx          context.Context
	decision     chan bool
}

func New(c Config) (*Engine, error) {
	if c.MaxBytes == 0 {
		c.MaxBytes = 128 << 10
	}
	if c.Timeout == 0 {
		c.Timeout = 15 * time.Second
	}
	if c.MaxBytes < 1 || c.MaxBytes > 8<<20 || c.Timeout < 0 {
		return nil, ErrInvalid
	}
	c.Allow.Roots = slices.Clone(c.Allow.Roots)
	c.Allow.Commands = slices.Clone(c.Allow.Commands)
	c.Allow.Tools = slices.Clone(c.Allow.Tools)
	c.Roots = maps.Clone(c.Roots)
	c.Writable = maps.Clone(c.Writable)
	roots := make(map[string]os.FileInfo)
	for name, dir := range c.Roots {
		if !validName(name) || !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" {
			return nil, ErrInvalid
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return nil, ErrInvalid
		}
		roots[name] = info
	}
	if c.SearchURL != "" && !serviceURL(c.SearchURL) {
		return nil, ErrInvalid
	}
	c.Commands = maps.Clone(c.Commands)
	for name, cmd := range c.Commands {
		if !validName(name) || !safeCommand(cmd) {
			return nil, ErrInvalid
		}
		cmd.Args = slices.Clone(cmd.Args)
		c.Commands[name] = cmd
	}
	c.Servers = maps.Clone(c.Servers)
	for name, server := range c.Servers {
		if !validName(name) || !serviceURL(server.URL) {
			return nil, ErrInvalid
		}
		for _, tool := range server.Tools {
			if !validName(tool) {
				return nil, ErrInvalid
			}
		}
		server.Tools = slices.Clone(server.Tools)
		c.Servers[name] = server
	}
	return &Engine{cfg: c, roots: roots, pending: make(map[string]pending), browsers: make(map[string]*browserSession)}, nil
}

func validText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func validName(s string) bool {
	return s != "" && len(s) <= 128 && validText(s) && !strings.ContainsAny(s, "/\\\r\n")
}

func contains(list []string, s string) bool {
	return list == nil || slices.Contains(list, s)
}

func (p Permissions) allows(c Call) bool {
	switch c.Kind {
	case Read, List, Find, Grep, Document:
		return p.Read && contains(p.Roots, c.Root)
	case Write, Edit, Delete, Move:
		return p.Write && contains(p.Roots, c.Root)
	case Web:
		return p.Web
	case Search:
		return p.Search
	case Browser:
		return p.Browser
	case CommandKind:
		return p.Command && contains(p.Commands, c.Name)
	case MCP:
		return p.MCP && contains(p.Tools, c.Server+"/"+c.Name)
	}
	return false
}

func (c Call) clone() Call {
	c.Args = slices.Clone(c.Args)
	c.Arguments = slices.Clone(c.Arguments)
	return c
}

// Decide consumes a pending approval for the initiating device and task only.
// The caller must derive deviceID from the authenticated session.
func (e *Engine) Decide(deviceID, taskID, approvalID string, approve bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.pending[approvalID]
	if !ok || p.device != deviceID || p.task != taskID {
		return ErrDenied
	}
	delete(e.pending, approvalID)
	if p.ctx.Err() != nil {
		return ErrExpired
	}
	p.decision <- approve
	return nil
}

func (e *Engine) consent(ctx context.Context, a Approval, publish func(Approval)) error {
	if publish == nil {
		return ErrDenied
	}
	a.ID = rand.Text()
	p := pending{a.DeviceID, a.TaskID, ctx, make(chan bool, 1)}
	e.mu.Lock()
	e.pending[a.ID] = p
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.pending, a.ID)
		e.mu.Unlock()
	}()
	publish(a)
	// Wait for the user for as long as the task lives. Cancellation (stop,
	// device revocation or shutdown) ends the wait instead of a timeout.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case approved := <-p.decision:
		if !approved {
			return ErrDenied
		}
		return nil
	}
}

func (s Scope) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.DeviceID == "" || s.TaskID == "" || s.Authorized == nil || !s.Authorized() {
		return ErrDenied
	}
	return ctx.Err()
}

// Execute blocks until completion, denial, expiry or cancellation. onApproval
// must publish promptly; it may call Decide synchronously. Only this captured
// copy of the inputs can execute. No network or process starts before consent.
func (e *Engine) Execute(ctx context.Context, s Scope, c Call, onApproval func(Approval)) (Result, error) {
	if err := s.check(ctx); err != nil {
		return Result{}, err
	}
	c = c.clone()
	if s.Workdir != nil {
		f := *s.Workdir
		s.Workdir = &f
		read := Call{Kind: Read, Root: f.Root}
		if s.Task.Roots == nil || !e.cfg.Allow.allows(read) || !s.Device.allows(read) || !s.Task.allows(read) {
			return Result{}, ErrDenied
		}
	}
	if !e.cfg.Allow.allows(c) || !s.Device.allows(c) || !s.Task.allows(c) ||
		(s.LocalOnly && c.Kind != Read && c.Kind != List && c.Kind != Find && c.Kind != Grep && c.Kind != Document && c.Kind != Write && c.Kind != Edit && c.Kind != Delete && c.Kind != Move) {
		return Result{}, ErrDenied
	}
	a := Approval{Call: c.clone(), Kind: c.Kind, DeviceID: s.DeviceID, TaskID: s.TaskID}
	var before snapshot
	switch c.Kind {
	case List, Find, Grep:
		// Listing, searching and content search are project-only reads. Never bypass a manual read policy.
		if s.Workdir == nil || c.Root != s.Workdir.Root || !e.cfg.PreapproveReads {
			return Result{}, ErrDenied
		}
		if c.Kind == Find || c.Kind == Grep {
			query := strings.TrimSpace(c.Query)
			if query == "" || len(query) > 256 || !validText(query) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = query, query
		}
	case Read, Write, Edit, Document:
		if e.roots[c.Root] == nil || s.Task.Roots == nil || (c.Kind == Write || c.Kind == Edit) && !e.cfg.Writable[c.Root] {
			return Result{}, ErrDenied
		}
		a.Target = c.Root + "/" + c.Path
		if s.Workdir != nil {
			a.Target = s.Workdir.Label() + "/" + c.Path
		}
		if c.Kind == Write {
			var err error
			before, a.Diff, err = e.preview(s, c)
			if err != nil {
				return Result{}, err
			}
			a.Detail = a.Diff
		} else if c.Kind == Edit {
			var err error
			before, a.Diff, c.Content, err = e.previewEdit(s, c)
			if err != nil {
				return Result{}, err
			}
			a.Detail = a.Diff
		} else if !e.cfg.PreapproveReads {
			dir, err := e.parent(s, c)
			if err != nil {
				return Result{}, err
			}
			before, err = version(dir, c)
			dir.Close()
			if err != nil {
				return Result{}, err
			}
		}
	case Delete, Move:
		var err error
		before, a.Target, a.Detail, err = e.prepareFileOp(s, c)
		if err != nil {
			return Result{}, err
		}
	case Web:
		if err := webURL(c.URL); err != nil {
			return Result{}, err
		}
		a.Target, a.Detail = c.URL, c.URL
	case Search:
		if e.cfg.SearchURL == "" {
			return Result{}, ErrDenied
		}
		if strings.TrimSpace(c.Query) == "" || len(c.Query) > 4096 || !validText(c.Query) {
			return Result{}, ErrInvalid
		}
		a.Target, a.Detail = e.cfg.SearchURL, c.Query
	case Browser:
		switch c.Action {
		case "open":
			if err := e.browserURL(c.URL); err != nil {
				return Result{}, err
			}
			a.Target, a.Detail = "open "+c.URL, c.URL
		case "read":
			if len(c.Selector) > 1024 || !validText(c.Selector) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = "read", c.Selector
		case "wait":
			if (strings.TrimSpace(c.Selector) == "" && strings.TrimSpace(c.Value) == "") ||
				len(c.Selector) > 1024 || len(c.Value) > 1024 || !validText(c.Selector) || !validText(c.Value) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = "wait", strings.TrimSpace(c.Selector+" "+c.Value)
		case "click":
			if strings.TrimSpace(c.Selector) == "" || len(c.Selector) > 1024 || !validText(c.Selector) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = "click "+c.Selector, c.Selector
		case "type":
			if strings.TrimSpace(c.Selector) == "" || len(c.Selector) > 1024 || len(c.Value) > 16384 || !validText(c.Selector) || !validText(c.Value) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = "type "+c.Selector, c.Selector+" = "+c.Value
		case "press":
			if strings.TrimSpace(c.Value) == "" || len(c.Value) > 64 || len(c.Selector) > 1024 || !validText(c.Value) || !validText(c.Selector) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = "press "+c.Value, c.Value
		case "eval":
			if strings.TrimSpace(c.Value) == "" || len(c.Value) > 16384 || !validText(c.Value) {
				return Result{}, ErrInvalid
			}
			a.Target, a.Detail = "eval", c.Value
		default:
			return Result{}, ErrInvalid
		}
	case CommandKind:
		cmd, ok := e.cfg.Commands[c.Name]
		if !ok || !cmd.matches(c.Args) {
			return Result{}, ErrDenied
		}
		args, _ := json.Marshal(append([]string{cmd.Path}, c.Args...))
		a.Target, a.Detail = cmd.Path, string(args)
		if s.Workdir != nil {
			a.Detail = "工作目录：" + s.Workdir.Label() + "\n" + a.Detail
		}
	case MCP:
		server, ok := e.cfg.Servers[c.Server]
		if !ok || !slices.Contains(server.Tools, c.Name) {
			return Result{}, ErrDenied
		}
		if err := validateArguments(c.Arguments, e.cfg.MaxBytes); err != nil {
			return Result{}, err
		}
		a.Target, a.Detail = server.URL+" "+c.Name, string(c.Arguments)
	}
	a.Summary = c.Kind + " " + a.Target
	preapproved := c.Kind == Read || c.Kind == List || c.Kind == Find || c.Kind == Grep || c.Kind == Document ||
		(c.Kind == Browser && (c.Action == "read" || c.Action == "wait"))
	if !preapproved || !e.cfg.PreapproveReads {
		if err := s.check(ctx); err != nil {
			return Result{}, err
		}
		if err := e.consent(ctx, a, onApproval); err != nil {
			return Result{}, err
		}
	}
	run, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()
	if err := s.check(run); err != nil {
		return Result{}, err
	}
	switch c.Kind {
	case List:
		return e.listProject(run, s, c.Path)
	case Find:
		return e.findProject(run, s, c.Query)
	case Grep:
		return e.grepProject(run, s, c.Query)
	case Read, Write, Edit:
		return e.file(run, s, c, before)
	case Document:
		return e.document(run, s, c, before)
	case Delete:
		return e.removeFile(run, s, c, before)
	case Move:
		return e.moveFile(run, s, c, before)
	case Web, Search:
		return e.fetch(run, s, c)
	case Browser:
		return e.runBrowser(run, s, c)
	case CommandKind:
		return e.runCommand(run, c, s.Workdir)
	case MCP:
		return e.callMCP(run, s, c)
	}
	return Result{}, ErrDenied
}

package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xuan/internal/knowledge"
	"xuan/internal/providers"
	"xuan/internal/store"
	"xuan/internal/tools"
)

type Root struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type Command struct {
	Name string `json:"name"`
	tools.Command
}

type Server struct {
	Name string `json:"name"`
	tools.Server
}

type Config struct {
	Models    []providers.Endpoint `json:"models"`
	Roots     []Root               `json:"roots"`
	Commands  []Command            `json:"commands"`
	MCP       []Server             `json:"mcp"`
	SearchURL string               `json:"searchURL"`
	// Embedding enables local-only vector reranking of search results. It is
	// off unless explicitly enabled with a local model; a disabled or invalid
	// embedder always degrades to pure keyword search.
	Embedding *Embedding `json:"embedding,omitempty"`
	// MemoryAutoSuggest proposes rule-derived memory candidates after a task
	// completes. Absent means enabled; set false to disable suggestions.
	MemoryAutoSuggest *bool `json:"memoryAutoSuggest,omitempty"`
}

// Embedding selects a loopback embedding model. The base URL is taken from the
// configured Ollama endpoint so a prompt never leaves the machine.
type Embedding struct {
	Enabled bool   `json:"enabled"`
	Model   string `json:"model"`
}

// MemoryAutoSuggestEnabled reports the effective switch. A config saved before
// the field existed keeps the default (on).
func (c Config) MemoryAutoSuggestEnabled() bool {
	return c.MemoryAutoSuggest == nil || *c.MemoryAutoSuggest
}

type policy struct {
	Config
	savedRoots []Root
	router     *providers.Router
	engine     *tools.Engine
	paths      map[string]string
	embedder   knowledge.Embedder
	embedKey   string
}

func compile(c Config, dataDir string) (*policy, error) {
	if len(c.Models) == 0 {
		return nil, providers.ErrConfig
	}
	router, err := providers.New(c.Models, nil)
	if err != nil {
		return nil, err
	}
	conf := tools.Config{
		Allow:           tools.Permissions{Read: true, Write: true, Search: c.SearchURL != "", Web: true, Browser: true, Command: true, MCP: true},
		PreapproveReads: true, SearchURL: c.SearchURL, Roots: map[string]string{}, Writable: map[string]bool{},
		Commands: map[string]tools.Command{}, Servers: map[string]tools.Server{},
	}
	for _, r := range c.Roots {
		path, err := filepath.EvalSymlinks(r.Path)
		if err != nil || conf.Roots[r.ID] != "" || !filepath.IsAbs(path) {
			return nil, ErrInvalid
		}
		// Never grant read or write access to the private daemon state.
		if dataDir != "" && (within(path, dataDir) || within(dataDir, path)) {
			return nil, ErrInvalid
		}
		conf.Roots[r.ID], conf.Writable[r.ID] = r.Path, r.Writable
	}
	for _, cmd := range c.Commands {
		if _, ok := conf.Commands[cmd.Name]; ok {
			return nil, ErrInvalid
		}
		conf.Commands[cmd.Name] = cmd.Command
	}
	for _, srv := range c.MCP {
		if _, ok := conf.Servers[srv.Name]; ok {
			return nil, ErrInvalid
		}
		conf.Servers[srv.Name] = srv.Server
	}
	engine, err := tools.New(conf)
	if err != nil {
		return nil, err
	}
	emb, key := buildEmbedder(c)
	return &policy{Config: c, savedRoots: c.Roots, router: router, engine: engine, paths: conf.Roots, embedder: emb, embedKey: key}, nil
}

// buildEmbedder wires a loopback-only local vector source. A disabled or
// invalid configuration yields a nil embedder (pure FTS) rather than failing
// the whole policy, so a missing model never locks out search.
func buildEmbedder(c Config) (knowledge.Embedder, string) {
	if c.Embedding == nil || !c.Embedding.Enabled {
		return nil, ""
	}
	base := ollamaBase(c.Models)
	if base == "" {
		return nil, ""
	}
	emb, err := providers.NewEmbedder(base, strings.TrimSpace(c.Embedding.Model))
	if err != nil {
		return nil, ""
	}
	return emb, base + "\x00" + emb.Model()
}

// ollamaBase returns the loopback base URL of the first configured Ollama
// endpoint, so embeddings reuse the same local server as chat.
func ollamaBase(models []providers.Endpoint) string {
	for _, m := range models {
		if m.Kind == providers.Ollama && m.BaseURL != "" {
			return strings.TrimRight(m.BaseURL, "/")
		}
	}
	return ""
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func New(s *store.Store, k *knowledge.Store, dataDir string) (*Controller, error) {
	c := Config{
		Models: []providers.Endpoint{{ID: "local", Name: "本地 Ollama", Kind: providers.Ollama, Model: "qwen3.5:9b-mlx", BaseURL: "http://127.0.0.1:11434"}},
		Roots:  []Root{}, Commands: []Command{}, MCP: []Server{},
	}
	var raw []byte
	err := s.DB.QueryRow(`SELECT config FROM settings WHERE id=1`).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// A disconnected drive must not lock the user out of the local controls.
	// Keep the saved entry editable but don't advertise or reactivate it
	// until a new configuration is validated or the daemon restarts.
	saved := c.Roots
	c.Roots = []Root{}
	for _, r := range saved {
		if info, e := os.Lstat(r.Path); e == nil && info.IsDir() {
			c.Roots = append(c.Roots, r)
		}
	}
	p, err := compile(c, dataDir)
	if err != nil {
		return nil, err
	}
	p.savedRoots = saved
	ctrl := &Controller{store: s, Knowledge: k, dir: dataDir, policy: p, jobs: map[string]*job{}, budget: taskBudget}
	k.SetEmbedder(p.embedder)
	if len(p.Roots) > 0 {
		ctrl.startIndexLocked(p.Roots)
	}
	return ctrl, nil
}

func (c *Controller) Config() Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.policy.Config
}

func (c *Controller) SavedConfig() Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg := c.policy.Config
	cfg.Roots = c.policy.savedRoots
	return cfg
}

func (c *Controller) Configure(ctx context.Context, cfg Config) error {
	c.modelMu.Lock()
	defer c.modelMu.Unlock()
	p, err := compile(cfg, c.dir)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.applyPolicyLocked(ctx, p)
}

// Persist the complete policy, including disconnected drives that must stay
// editable on the Mac without being reactivated by an unrelated change.
func (c *Controller) applyPolicyLocked(ctx context.Context, p *policy) error {
	cfg := p.Config
	cfg.Roots = p.savedRoots
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if c.closing {
		return ErrState
	}
	// Tool policy changes invalidate every previously approved operation.
	// A model-only snapshot retains the exact same engine and root bindings.
	engineChanged := p.engine != c.policy.engine
	// Enabling, disabling or switching the embedding model must rebuild the
	// vector index; keyword search itself is unaffected.
	embedderChanged := p.embedKey != c.policy.embedKey
	if engineChanged || embedderChanged {
		for _, j := range c.jobs {
			j.cancel()
		}
		c.stopIndex()
	}
	if engineChanged {
		for _, root := range c.policy.savedRoots {
			if p.paths[root.ID] != root.Path {
				if err := c.Knowledge.Revoke(ctx, root.ID); err != nil {
					return err
				}
			}
		}
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT OR REPLACE INTO settings(id,config) VALUES(1,?)`, raw); err != nil {
		return err
	}
	c.policy = p
	c.Knowledge.SetEmbedder(p.embedder)
	if (engineChanged || embedderChanged) && len(p.Roots) > 0 {
		c.startIndexLocked(p.Roots)
	}
	return nil
}

// Called under mu. Indexing never needs mu to finish. Wait before revoking
// so an old queued root cannot recreate the index under a new policy.
func (c *Controller) stopIndex() {
	if c.indexCancel != nil {
		c.indexCancel()
		<-c.indexDone
		c.indexCancel = nil
	}
}

func (c *Controller) startIndexLocked(roots []Root) {
	c.stopIndex()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.indexCancel, c.indexDone = cancel, done
	list := slices.Clone(roots)
	go func() {
		defer close(done)
		defer cancel()
		for _, r := range list {
			if ctx.Err() != nil {
				return
			}
			_, _ = c.Knowledge.Index(ctx, r.ID, r.Path)
		}
	}()
}

func (c *Controller) Reindex(ctx context.Context) error {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return ErrState
	}
	c.stopIndex()
	roots := c.policy.Roots
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.indexCancel, c.indexDone = cancel, done
	c.mu.Unlock()
	defer close(done)
	defer cancel()
	var firstErr error
	for _, r := range roots {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := c.Knowledge.Index(ctx, r.ID, r.Path); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *Controller) Search(ctx context.Context, q string, roots []string) ([]store.Citation, error) {
	c.mu.Lock()
	p := c.policy
	c.mu.Unlock()
	out, err := p.search(ctx, c.Knowledge.Search, q, roots)
	if err == nil && len(out) == 0 {
		out, err = p.search(ctx, c.Knowledge.SearchPrompt, q, roots)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.policy != p {
		return nil, ErrDenied
	}
	return out, err
}

type searchFn func(context.Context, string, map[string]string, int) ([]knowledge.Citation, error)

func (p *policy) search(ctx context.Context, search searchFn, q string, roots []string) ([]store.Citation, error) {
	allowed := map[string]string{}
	for id, path := range p.paths {
		if roots == nil || slices.Contains(roots, id) {
			allowed[id] = path
		}
	}
	results, err := search(ctx, q, allowed, 8)
	out := []store.Citation{}
	for _, r := range results {
		out = append(out, store.Citation{Root: r.Root, Path: r.Path, Text: r.Text, Paragraph: r.Paragraph})
	}
	return out, err
}

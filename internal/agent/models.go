package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"xuan/internal/providers"
)

// ModelFields deliberately excludes IDs, capabilities, secrets and tool policy.
type ModelFields struct {
	Name     string         `json:"name"`
	Model    string         `json:"model"`
	Provider providers.Kind `json:"provider"`
	URL      string         `json:"url"`
}

type ModelChange struct {
	Revision string       `json:"revision"`
	Action   string       `json:"action"`
	ID       string       `json:"id"`
	Fields   *ModelFields `json:"fields"`
}

func ModelRevision(models []providers.Endpoint) string {
	raw, _ := json.Marshal(models)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (edit ModelChange) apply(models []providers.Endpoint, key string) ([]providers.Endpoint, string, error) {
	if edit.Revision != ModelRevision(models) {
		return nil, "", ErrState
	}
	next := slices.Clone(models)
	i := slices.IndexFunc(models, func(m providers.Endpoint) bool { return m.ID == edit.ID })
	if edit.ID != "" && i < 0 {
		return nil, "", ErrState
	}
	if edit.Action != "save" && (edit.Fields != nil || key != "" || i < 0) {
		return nil, "", ErrInvalid
	}
	switch edit.Action {
	case "default":
		copy(next[1:], next[:i])
		next[0] = models[i]
		return next, "", nil
	case "remove":
		if len(models) < 2 {
			return nil, "", ErrInvalid
		}
		return slices.Delete(next, i, i+1), "", nil
	case "save":
		if edit.Fields == nil || (i < 0 && len(models) >= 128) {
			return nil, "", ErrInvalid
		}
	default:
		return nil, "", ErrInvalid
	}

	f := edit.Fields
	m := providers.Endpoint{
		Name: strings.TrimSpace(f.Name), Model: strings.TrimSpace(f.Model),
		Kind: f.Provider, BaseURL: strings.TrimRight(strings.TrimSpace(f.URL), "/"),
	}
	if m.Name == "" || len(m.Name) > 256 || len(m.Model) > 256 || len(m.BaseURL) > 2048 ||
		strings.IndexFunc(m.Name+m.Model+m.BaseURL, unicode.IsControl) >= 0 ||
		strings.IndexFunc(m.Model, unicode.IsSpace) >= 0 ||
		len(key) > 4096 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 ||
		key != "" && (m.Kind == providers.Ollama || strings.Contains(m.Name, key) ||
			strings.Contains(m.Model, key) || strings.Contains(m.BaseURL, key)) {
		return nil, "", providers.ErrConfig
	}
	if m.Kind != providers.Ollama && key == "" && !slices.ContainsFunc(models, func(e providers.Endpoint) bool {
		return e.Kind != providers.Ollama && strings.TrimRight(e.BaseURL, "/") == m.BaseURL
	}) {
		// A new endpoint must get its own key. Never copy one from the previous account.
		return nil, "", providers.ErrKeychain
	}
	if i >= 0 {
		old := models[i]
		m.Capabilities = old.Capabilities
		// Don't retarget a plan that was already shown to another browser.
		if old.Kind == m.Kind && old.Model == m.Model && strings.TrimRight(old.BaseURL, "/") == m.BaseURL {
			m.ID = old.ID
		}
	} else {
		i = len(next)
		next = append(next, providers.Endpoint{})
	}
	if m.ID == "" {
		m.ID = "model-" + rand.Text()
	}
	next[i] = m
	return next, m.BaseURL, nil
}

// ChangeModel updates only the routing snapshot. Active jobs keep their original
// endpoints and approval bindings; roots, the tools engine and indexing stay live.
func (c *Controller) ChangeModel(ctx context.Context, device string, edit ModelChange, key string) error {
	return c.changeModel(ctx, device, edit, key, providers.SaveKey)
}

func (c *Controller) changeModel(ctx context.Context, device string, edit ModelChange, key string, saveKey func(string, string) error) error {
	c.modelMu.Lock()
	defer c.modelMu.Unlock()
	models, account, err := edit.apply(c.Config().Models, key)
	if err != nil {
		return err
	}
	router, err := providers.New(models, nil)
	if err != nil {
		return err
	}
	if key != "" {
		if _, err := c.Check(ctx, device); err != nil {
			return ErrDenied
		}
		if saveKey(account, key) != nil {
			return providers.ErrKeychain
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.Check(ctx, device); err != nil {
		return ErrDenied
	}
	// A folder confirmation may have completed while the Keychain was open.
	// Always overlay just these two fields onto the latest policy.
	p := *c.policy
	p.Models, p.router = models, router
	// The embedding base URL follows the Ollama endpoint, so a changed URL
	// must rebuild the local embedder.
	p.embedder, p.embedKey = buildEmbedder(p.Config)
	return c.applyPolicyLocked(ctx, &p)
}

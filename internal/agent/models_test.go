package agent

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"xuan/internal/providers"
)

func TestModelChangesKeepPolicyAndApprovals(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Name: "笔记", Path: t.TempDir(), Writable: true}}
	cfg.SearchURL = "https://search.invalid/"
	cfg.Models[0].Capabilities = providers.Capabilities{Streaming: true, Cancellation: true, ContextTokens: 16384}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	const key = "synthetic-credential"
	const base = "https://example.invalid/custom/v1"
	change := ModelChange{Action: "save", Revision: ModelRevision(cfg.Models),
		Fields: &ModelFields{Name: "在线", Provider: providers.OpenAI, Model: "test", URL: base + "///"}}
	var writes int
	save := func(account, value string) error {
		writes++
		if account != base || value != key {
			t.Error("incorrect account or secret")
		}
		return nil
	}
	if err := c.changeModel(ctx, d.ID, change, key, save); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := c.store.DB.QueryRow("SELECT config FROM settings WHERE id=1").Scan(&raw); err != nil || strings.Contains(raw, key) {
		t.Fatal("unexpected settings contents", err)
	}
	if err := c.changeModel(ctx, d.ID, change, key, save); !errors.Is(err, ErrState) || writes != 1 {
		t.Fatal("stale change reached Keychain", err)
	}
	cloud := c.Config().Models[1]
	task, err := c.Plan(ctx, d, Spec{Prompt: "hello", Model: cloud.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx, d, task.ID, nil); err != nil {
		t.Fatal(err)
	}
	a := waitStatus(t, c, d, task.ID, "waiting").Approval
	if a == nil || !strings.Contains(a.Summary, base) {
		t.Fatal("expected consent for original endpoint")
	}
	set := func(action, id string, fields *ModelFields) {
		t.Helper()
		edit := ModelChange{Action: action, ID: id, Fields: fields, Revision: ModelRevision(c.Config().Models)}
		if err := c.changeModel(ctx, d.ID, edit, "", save); err != nil {
			t.Fatal(err)
		}
	}
	set("default", cloud.ID, nil)
	if plan, err := c.Plan(ctx, d, Spec{Prompt: "test"}); err != nil || plan.Model != cloud.ID {
		t.Fatal("new default not active", err)
	}
	if plan, err := c.Plan(ctx, d, Spec{Prompt: "test", LocalOnly: true}); err != nil || plan.Model != "local" {
		t.Fatal("ignored local mode", err)
	}
	d.Permissions = []string{"chat"}
	if _, err := c.Plan(ctx, d, Spec{Prompt: "test", Model: cloud.ID}); !errors.Is(err, providers.ErrLocalOnly) {
		t.Fatal("model change granted cloud access", err)
	}
	set("remove", cloud.ID, nil)
	if err := c.Decide(ctx, d, task.ID, a.ID, false); err != nil {
		t.Fatal("active approval lost", err)
	}
	waitStatus(t, c, d, task.ID, "failed")
	plan, err := c.Plan(ctx, d, Spec{Prompt: "test", LocalOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	set("save", "local", &ModelFields{Name: "本机", Provider: providers.Ollama, URL: cfg.Models[0].BaseURL, Model: "qwen:7b-mlx"})
	if err := c.Run(ctx, d, plan.ID, nil); !errors.Is(err, providers.ErrUnavailable) {
		t.Fatal("old plan retargeted", err)
	}
	restored, err := New(c.store, c.Knowledge, c.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	got := restored.SavedConfig()
	if !reflect.DeepEqual(got, c.SavedConfig()) || !reflect.DeepEqual(got.Roots, cfg.Roots) ||
		got.SearchURL != cfg.SearchURL || got.Models[0].Capabilities != cfg.Models[0].Capabilities ||
		got.Models[0].Model != "qwen:7b-mlx" || writes != 1 {
		t.Fatal("model or unrelated settings lost")
	}
}

func TestFolderConfirmationDuringModelChange(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	dir := t.TempDir()
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Name: "笔记", Path: dir, Writable: true}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	pending, err := c.RequestFolder(d, false, FolderChange{Action: "read", Root: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	edit := ModelChange{Action: "save", Revision: ModelRevision(cfg.Models),
		Fields: &ModelFields{"test", "test", providers.Anthropic, "https://test.invalid/v1"}}
	err = c.changeModel(ctx, d.ID, edit, "fake-value", func(string, string) error {
		return c.ConfirmFolder(ctx, pending.ID, true, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	after := c.SavedConfig()
	if after.Roots[0].Writable || after.Models[1].Kind != providers.Anthropic {
		t.Fatal("concurrent change lost")
	}
	pending, err = c.RequestFolder(d, false, FolderChange{Action: "revoke", Root: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ConfirmFolder(ctx, pending.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	restored, err := New(c.store, c.Knowledge, c.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if got := restored.SavedConfig(); len(got.Roots) != 0 || !reflect.DeepEqual(got.Models, after.Models) {
		t.Fatal("folder change did not preserve models")
	}
}

func TestModelChangeRetainsDisconnectedRoot(t *testing.T) {
	c, d := controller(t)
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "offline", Path: t.TempDir()}}
	if err := c.Configure(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg.Roots[0].Path); err != nil {
		t.Fatal(err)
	}
	restored, err := New(c.store, c.Knowledge, c.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	restored.Check = c.Check
	edit := ModelChange{Revision: ModelRevision(cfg.Models), Action: "save",
		Fields: &ModelFields{Name: "local", Model: "test", Provider: providers.Ollama, URL: cfg.Models[0].BaseURL}}
	if err := restored.ChangeModel(t.Context(), d.ID, edit, ""); err != nil {
		t.Fatal(err)
	}
	again, err := New(c.store, c.Knowledge, c.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if len(again.Config().Roots) != 0 || !reflect.DeepEqual(again.SavedConfig().Roots, cfg.Roots) {
		t.Fatal("disconnected directory was reactivated or lost")
	}
}

func TestModelCredentialValidationAndFailure(t *testing.T) {
	c, d := controller(t)
	cfg := c.Config()
	revision := ModelRevision(cfg.Models)
	const secret = "not-a-real-key"
	writes := 0
	save := func(account, value string) error {
		writes++
		return errors.New(secret)
	}
	for _, fields := range []ModelFields{
		{"local", "test", providers.Ollama, cfg.Models[0].BaseURL},
		{"cloud", "test", providers.OpenAI, "http://insecure.invalid/v1"},
		{"cloud", "test", providers.Anthropic, "https://user@host.invalid/v1"},
		{"cloud", "test", providers.Gemini, "https://host.invalid/?key=x"},
		{"cloud", "models/test", providers.Gemini, "https://host.invalid/v1beta"},
		{"cloud", "test", providers.OpenAI, "https://host.invalid/" + secret},
	} {
		edit := ModelChange{Action: "save", Revision: revision, Fields: &fields}
		if err := c.changeModel(t.Context(), d.ID, edit, secret, save); err == nil || writes != 0 {
			t.Fatal("accepted invalid model")
		}
	}
	edit := ModelChange{Action: "save", Revision: revision, Fields: &ModelFields{"test", "test", providers.OpenAI, "https://test.invalid/v1"}}
	err := c.changeModel(t.Context(), d.ID, edit, secret, save)
	if err != providers.ErrKeychain || writes != 1 || ModelRevision(c.Config().Models) != revision {
		t.Fatal("keychain failure leaked or changed configuration")
	}
}

func TestBuildEmbedderHonorsConfig(t *testing.T) {
	local := []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "chat", BaseURL: "http://127.0.0.1:11434"}}
	if emb, key := buildEmbedder(Config{Models: local}); emb != nil || key != "" {
		t.Fatal("missing embedding config wired an embedder")
	}
	if emb, key := buildEmbedder(Config{Models: local, Embedding: &Embedding{Model: "m"}}); emb != nil || key != "" {
		t.Fatal("disabled embedding wired an embedder")
	}
	if emb, _ := buildEmbedder(Config{Models: local, Embedding: &Embedding{Enabled: true}}); emb != nil {
		t.Fatal("empty embedding model accepted")
	}
	emb, key := buildEmbedder(Config{Models: local, Embedding: &Embedding{Enabled: true, Model: "embeddinggemma-2:740m"}})
	if emb == nil || emb.Model() != "embeddinggemma-2:740m" || !strings.Contains(key, "embeddinggemma-2:740m") {
		t.Fatalf("enabled embedding not wired: %v %q", emb, key)
	}
	cloud := []providers.Endpoint{{Kind: providers.OpenAI, BaseURL: "https://api.invalid/v1"}}
	if emb, _ := buildEmbedder(Config{Models: cloud, Embedding: &Embedding{Enabled: true, Model: "m"}}); emb != nil {
		t.Fatal("cloud-only config wired a local embedder")
	}
	remote := []providers.Endpoint{{Kind: providers.Ollama, BaseURL: "http://example.invalid"}}
	if emb, _ := buildEmbedder(Config{Models: remote, Embedding: &Embedding{Enabled: true, Model: "m"}}); emb != nil {
		t.Fatal("non-loopback embedding base accepted")
	}
}

func TestConfigureTogglesLocalEmbedding(t *testing.T) {
	c, _ := controller(t)
	ctx := t.Context()
	if c.policy.embedKey != "" || c.policy.embedder != nil {
		t.Fatal("embedding enabled by default")
	}
	cfg := c.Config()
	cfg.Embedding = &Embedding{Enabled: true, Model: "embeddinggemma-2:740m"}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if c.policy.embedder == nil || c.policy.embedKey == "" {
		t.Fatal("embedding not wired after configure")
	}
	if saved := c.SavedConfig(); saved.Embedding == nil || !saved.Embedding.Enabled {
		t.Fatal("embedding not persisted")
	}
	cfg.Embedding = &Embedding{Enabled: false}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if c.policy.embedder != nil || c.policy.embedKey != "" {
		t.Fatal("embedding not disabled")
	}
}

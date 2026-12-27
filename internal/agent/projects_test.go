package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xuan/internal/access"
	"xuan/internal/providers"
	"xuan/internal/tools"
)

func TestProjectScopeHistoryRetrievalAndRebinding(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	cfg := c.Config()
	base := t.TempDir()
	cfg.Roots = []Root{{ID: "notes", Path: base}, {ID: "other", Path: t.TempDir()}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	const rel = "资料/%_"
	if err := os.MkdirAll(filepath.Join(base, rel), 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		rel + "/a.md": "keyword inside", "资料/b.md": "keyword parent", "c.md": "keyword outside",
	} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Reindex(ctx); err != nil {
		t.Fatal(err)
	}
	_, binding, err := c.Folders(d, "notes", rel)
	if err != nil {
		t.Fatal(err)
	}
	in := ProjectSpec{Name: " 读书会 ", Root: "notes", Path: rel, Binding: binding}
	weak := access.Device{Permissions: []string{"chat", "write"}}
	if _, _, err := c.Folders(weak, "notes", ""); err == nil {
		t.Fatal("write-only device listed directories")
	}
	if _, err := c.CreateProject(ctx, weak, in); err == nil {
		t.Fatal("write-only device created project")
	}
	if _, err := c.Projects(ctx, weak); err == nil {
		t.Fatal("write-only device listed projects")
	}
	for _, name := range []string{" ", "x\ny", strings.Repeat("书", 65)} {
		bad := in
		bad.Name = name
		if _, err := c.CreateProject(ctx, d, bad); err == nil {
			t.Fatal("invalid project name accepted")
		}
	}
	project, err := c.CreateProject(ctx, d, in)
	if err != nil || project.Name != "读书会" {
		t.Fatal(project, err)
	}
	spec := Spec{ProjectID: project.ID, Prompt: "keyword", Permissions: []string{"read"}, Roots: []string{"notes"}}
	for _, roots := range [][]string{nil, {"other"}, {"notes", "other"}} {
		bad := spec
		bad.Roots = roots
		if _, err := c.Plan(ctx, d, bad); err == nil {
			t.Fatal("conflicting roots accepted", roots)
		}
	}
	for _, perms := range [][]string{nil, {"write"}, {"read", "write"}} {
		bad := spec
		bad.Permissions = perms
		if _, err := c.Plan(ctx, d, bad); err == nil {
			t.Fatal("invalid project permissions accepted", perms)
		}
	}
	task, err := c.Plan(ctx, d, spec)
	if err != nil || task.Project == nil || Visible(weak, task) {
		t.Fatal(task, err)
	}
	f := folder(project)
	req, err := c.prepare(&job{ctx: ctx, policy: c.policy, workdir: &f}, &task)
	if err != nil || len(task.Citations) != 1 || task.Citations[0].Text != "keyword inside" {
		t.Fatal(task.Citations, err)
	}
	if !strings.Contains(req.Messages[0].Content, time.Now().Format("2006-01-02")) {
		t.Fatal("system prompt missing current date:", req.Messages[0].Content)
	}
	data, _ := json.Marshal(req.Messages)
	if !strings.Contains(string(data), "[a.md ¶1]") || strings.Contains(string(data), "notes/a.md") || strings.Contains(string(data), "outside") {
		t.Fatal(string(data))
	}
	task.Status = "completed"
	if err := c.store.Save(&task, task.Status, "done"); err != nil {
		t.Fatal(err)
	}
	spec.ParentID = task.ID
	spec.ProjectID = "another"
	if _, err := c.Plan(ctx, d, spec); err == nil {
		t.Fatal("project switched during continuation")
	}
	spec.ProjectID = ""
	next, err := c.Plan(ctx, d, spec)
	if err != nil || next.Project == nil || next.Project.ID != project.ID {
		t.Fatal("missing inherited project", err)
	}
	cfg.Roots = []Root{{ID: "notes", Path: t.TempDir()}}
	if err := os.MkdirAll(filepath.Join(cfg.Roots[0].Path, rel), 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx, d, next.ID, nil); err == nil {
		t.Fatal("ran under rebound root")
	}
	if _, err := c.CreateProject(ctx, d, in); err == nil {
		t.Fatal("accepted stale folder selection")
	}
	if projects, err := c.Projects(ctx, d); err != nil || len(projects) != 0 {
		t.Fatal("rebound root still listed", projects, err)
	}
}

func TestProjectToolFailuresStayBoundedAndPrivate(t *testing.T) {
	const read = `{"function":{"name":"read","arguments":{"path":"sensitive.md"}}}`
	const write = `{"function":{"name":"write","arguments":{"path":"new.md","content":"sensitive"}}}`
	for _, tc := range []struct {
		name, calls, want string
		rounds            int32
	}{
		{"missing", read, tools.ErrPath.Error(), 3},
		{"wrong root", `{"function":{"name":"read","arguments":{"root":"sensitive","path":"exists.md"}}}`, errProjectRoot.Error(), 3},
		{"wrong write root", `{"function":{"name":"write","arguments":{"root":"sensitive","path":"new.md","content":"x"}}}`, errProjectRoot.Error(), 1},
		{"mixed batch", read + "," + write, tools.ErrPath.Error(), 1},
		{"outside", `{"function":{"name":"read","arguments":{"path":"../sensitive.md"}}}`, tools.ErrInvalid.Error(), 1},
		{"undeclared", `{"function":{"name":"sensitive","arguments":{}}}`, "invalid or incomplete model stream [tool_not_declared]", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rounds atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				rounds.Add(1)
				io.WriteString(w, `{"done":true,"message":{"tool_calls":[`+tc.calls+`]}}`)
			}))
			defer mock.Close()
			c, d := controller(t)
			ctx := t.Context()
			cfg := c.Config()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "exists.md"), []byte("secret"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg.Roots = []Root{{ID: "notes", Path: dir, Writable: true}, {ID: "sensitive", Path: t.TempDir()}}
			cfg.Models = []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL}}
			if err := c.Configure(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			_, binding, err := c.Folders(d, "notes", "")
			if err != nil {
				t.Fatal(err)
			}
			project, err := c.CreateProject(ctx, d, ProjectSpec{Name: "test", Root: "notes", Binding: binding})
			if err != nil {
				t.Fatal(err)
			}
			task, err := c.Plan(ctx, d, Spec{Prompt: "test", ProjectID: project.ID, Roots: []string{"notes"}, LocalOnly: true, Permissions: []string{"read", "write"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Run(ctx, d, task.ID, nil); err != nil {
				t.Fatal(err)
			}
			failed := waitStatus(t, c, d, task.ID, "failed")
			audit, err := c.store.Audit(ctx, task.ID)
			raw, _ := json.Marshal(audit)
			if err != nil || failed.Error != tc.want || rounds.Load() != tc.rounds ||
				strings.Contains(string(raw), "sensitive") || !strings.Contains(string(raw), tc.want) {
				t.Fatalf("error %q, rounds %d, audit %s, err %v", failed.Error, rounds.Load(), raw, err)
			}
		})
	}
}

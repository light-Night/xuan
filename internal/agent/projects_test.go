package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xuan/internal/access"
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
	data, _ := json.Marshal(req.Messages)
	if !strings.Contains(string(data), "notes/a.md") || strings.Contains(string(data), "outside") {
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

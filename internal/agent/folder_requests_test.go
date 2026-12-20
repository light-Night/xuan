package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"xuan/internal/access"
)

func request(t *testing.T, c *Controller, d access.Device, action, root string) string {
	t.Helper()
	v, err := c.RequestFolder(d, true, FolderChange{action, root})
	if err != nil || v.Status != "pending" {
		t.Fatal(v, err)
	}
	return v.ID
}

func TestFolderConsentIsSingleUseBoundToDeviceAndExpires(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	weak := access.Device{Permissions: []string{"chat"}}
	if _, err := c.RequestFolder(weak, false, FolderChange{Action: "add"}); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-only device opened the picker", err)
	}
	for _, spec := range []FolderChange{{"add", "/tmp"}, {"revoke", "unknown"}, {"allow", ""}} {
		if _, err := c.RequestFolder(d, false, spec); err == nil {
			t.Fatal("accepted", spec)
		}
	}
	ready := make(chan *FolderPrompt, 1)
	go func() { ready <- c.PendingFolder(ctx, true) }()
	id := request(t, c, d, "add", "")
	select {
	case p := <-ready:
		if p == nil || !p.Remote || p.ID != id || p.Target != nil {
			t.Fatal(p)
		}
	case <-time.After(time.Second):
		t.Fatal("did not wake host")
	}
	if _, err := c.RequestFolder(d, true, FolderChange{Action: "add"}); !errors.Is(err, errFolderBusy) {
		t.Fatal("queued another prompt", err)
	}
	other := d
	other.ID = "another"
	if got, _ := c.FolderStatus(other, id, true); got.Status != "expired" {
		t.Fatal("another device accessed the pending request")
	}
	if got, _ := c.FolderStatus(d, id, true); got.Status != "denied" {
		t.Fatal(got)
	}
	path := t.TempDir()
	reject := func() {
		t.Helper()
		if c.ConfirmFolder(ctx, id, true, path) == nil || len(c.Config().Roots) != 0 {
			t.Fatal("accepted stale request")
		}
	}
	reject()
	id = request(t, c, d, "add", "")
	c.folders.byDevice[d.ID].result.ExpiresAt = time.Now()
	reject()
	id = request(t, c, d, "add", "")
	c.Revoke(d.ID)
	reject()
	id = request(t, c, d, "add", "")
	if err := c.ConfirmFolder(ctx, id, true, c.dir); err == nil {
		t.Fatal("accepted private state")
	}
	reject()
	id = request(t, c, d, "add", "")
	c.Check = func(context.Context, string) (access.Device, error) { return weak, nil }
	reject()
}

func TestFolderChangesPreserveLatestPolicyAndProjectScope(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	id := request(t, c, d, "add", "")
	cfg := c.Config()
	cfg.Models = slices.Clone(cfg.Models)
	cfg.Models[0].Name = "Changed while waiting for the picker"
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ConfirmFolder(ctx, id, true, dir); err != nil {
		t.Fatal(err)
	}
	res, _ := c.FolderStatus(d, id, false)
	root := c.Config().Roots[0]
	if res.Status != "approved" || res.Root != root.ID || root.Path != dir || root.Writable ||
		cfg.Models[0].Name != c.Config().Models[0].Name {
		t.Fatal(res, root)
	}
	if err := c.ConfirmFolder(ctx, id, true, dir); err == nil {
		t.Fatal("replayed a decision")
	}
	_, binding, err := c.Folders(d, root.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	project, err := c.CreateProject(ctx, d, ProjectSpec{Name: "New", Root: root.ID, Binding: binding})
	if err != nil {
		t.Fatal(err)
	}
	read := access.Device{Permissions: []string{"read"}}
	if _, err := c.RequestFolder(read, false, FolderChange{"write", root.ID}); !errors.Is(err, ErrDenied) {
		t.Fatal("device without write requested write", err)
	}
	for _, action := range []string{"add", "write", "read", "revoke"} {
		target, path := root.ID, ""
		if action == "add" {
			target, path = "", dir
		}
		id = request(t, c, d, action, target)
		if err := c.ConfirmFolder(ctx, id, true, path); err != nil {
			t.Fatal(err)
		}
		roots := c.Config().Roots
		if action != "revoke" && (len(roots) != 1 || roots[0].Writable != (action == "write")) {
			t.Fatal(roots)
		}
	}
	if len(c.SavedConfig().Roots) != 0 {
		t.Fatal("grant remained after revocation")
	}
	if _, err := c.Plan(ctx, d, Spec{Prompt: "read", ProjectID: project.ID, Permissions: []string{"read"}, Roots: []string{root.ID}}); err == nil {
		t.Fatal("used a revoked project")
	}
}

func TestFolderConsentRejectsReboundTargets(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	cfg := c.Config()
	path := t.TempDir()
	cfg.Roots = []Root{{ID: "docs", Path: path}}
	if err := c.Configure(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	id := request(t, c, d, "write", "docs")
	if err := os.Rename(path, filepath.Join(t.TempDir(), "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.ConfirmFolder(ctx, id, true, ""); err == nil || c.Config().Roots[0].Writable {
		t.Fatal("allowed replaced folder")
	}
}

package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"xuan/internal/access"
)

var errFolderBusy = errors.New("Mac 正在处理目录请求，请稍后重试")

// The browser can name an existing grant, never a path or a new root.
type FolderChange struct {
	Action string `json:"action"`
	Root   string `json:"root"`
}

type FolderResult struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expiresAt"`
	Root      string    `json:"root,omitempty"`
}

// FolderPrompt is only exposed on the private admin socket.
type FolderPrompt struct {
	ID        string    `json:"id"`
	Device    string    `json:"device"`
	Remote    bool      `json:"remote"`
	Action    string    `json:"action"`
	Target    *Root     `json:"target,omitempty"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type folderRequest struct {
	prompt FolderPrompt
	result FolderResult
}

// Guarded by Controller.mu. At most one pending panel on the Mac, and one
// short-lived result per device. No outstanding consent survives a restart.
type folderRequests struct {
	byDevice map[string]*folderRequest
	wake     chan struct{}
}

func (q *folderRequests) pending() (string, *folderRequest) {
	for device, r := range q.byDevice {
		if !time.Now().Before(r.result.ExpiresAt) {
			delete(q.byDevice, device)
		} else if r.result.Status == "pending" {
			return device, r
		}
	}
	return "", nil
}

func (c *Controller) RequestFolder(d access.Device, remote bool, in FolderChange) (FolderResult, error) {
	if !d.Has("read") || in.Action == "write" && !d.Has("write") {
		return FolderResult{}, ErrDenied
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, p := c.folders.pending(); p != nil || c.closing {
		return FolderResult{}, errFolderBusy
	}
	var target *Root
	switch in.Action {
	case "add":
		if in.Root != "" {
			return FolderResult{}, ErrInvalid
		}
	case "revoke", "read", "write":
		for _, root := range c.policy.Roots {
			if root.ID == in.Root {
				target = &root
				break
			}
		}
		if target == nil || in.Action != "revoke" && target.Writable == (in.Action == "write") {
			return FolderResult{}, errFolder
		}
	default:
		return FolderResult{}, ErrInvalid
	}
	result := FolderResult{ID: rand.Text(), Status: "pending", ExpiresAt: time.Now().UTC().Add(2 * time.Minute)}
	prompt := FolderPrompt{ID: result.ID, Device: d.Name, Remote: remote, Action: in.Action, Target: target, ExpiresAt: result.ExpiresAt}
	if c.folders.byDevice == nil {
		c.folders.byDevice = make(map[string]*folderRequest)
	}
	c.folders.byDevice[d.ID] = &folderRequest{prompt, result}
	if c.folders.wake != nil {
		close(c.folders.wake)
		c.folders.wake = nil
	}
	return result, nil
}

func (c *Controller) FolderStatus(d access.Device, id string, cancel bool) (FolderResult, error) {
	if !d.Has("read") {
		return FolderResult{}, ErrDenied
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.folders.byDevice[d.ID]
	if r == nil || r.result.ID != id || !time.Now().Before(r.result.ExpiresAt) {
		return FolderResult{ID: id, Status: "expired"}, nil
	}
	if cancel && r.result.Status == "pending" {
		r.result.Status = "denied"
	}
	return r.result, nil
}

// The menu bar app can wait without periodically launching an admin client
// just to find out whether the browser requested a panel.
func (c *Controller) PendingFolder(ctx context.Context, wait bool) *FolderPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, r := c.folders.pending()
	if r == nil && wait {
		if c.folders.wake == nil {
			c.folders.wake = make(chan struct{})
		}
		wake := c.folders.wake
		c.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
		case <-time.After(45 * time.Second):
		}
		c.mu.Lock()
		_, r = c.folders.pending()
	}
	if r == nil {
		return nil
	}
	return &r.prompt
}

// Only the Mac supplies the selected path. Revalidate the device and the
// exact grant displayed in the panel, then edit the latest policy under mu.
func (c *Controller) ConfirmFolder(ctx context.Context, id string, allow bool, path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	device, r := c.folders.pending()
	if r == nil || r.prompt.ID != id || c.closing {
		return ErrState
	}
	r.result.Status = "denied"
	if !allow {
		return nil
	}
	d, err := c.Check(ctx, device)
	if err != nil || !d.Has("read") || r.prompt.Action == "write" && !d.Has("write") {
		return ErrDenied
	}
	r.result.Status = "failed"
	cfg := c.policy.Config
	cfg.Roots = slices.Clone(cfg.Roots)
	saved := slices.Clone(c.policy.savedRoots)
	if r.prompt.Action == "add" {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !filepath.IsAbs(path) || resolved != path {
			return ErrInvalid
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return ErrInvalid
		}
		for _, root := range cfg.Roots {
			if existing, err := os.Stat(root.Path); err == nil && os.SameFile(info, existing) {
				r.result.Status, r.result.Root = "approved", root.ID
				return nil
			}
		}
		root := Root{ID: "dir-" + rand.Text(), Name: filepath.Base(path), Path: path}
		cfg.Roots = append(cfg.Roots, root)
		saved = append(saved, root)
		r.result.Root = root.ID
	} else {
		target := *r.prompt.Target
		i, j := slices.Index(cfg.Roots, target), slices.Index(saved, target)
		if path != "" || i < 0 || j < 0 {
			return errFolder
		}
		if r.prompt.Action == "revoke" {
			cfg.Roots = slices.Delete(cfg.Roots, i, i+1)
			saved = slices.Delete(saved, j, j+1)
		} else {
			cfg.Roots[i].Writable = r.prompt.Action == "write"
			saved[j].Writable = cfg.Roots[i].Writable
		}
	}
	p, err := compile(cfg, c.dir)
	if err != nil {
		return err
	}
	for _, root := range c.policy.Roots {
		if p.paths[root.ID] != "" && !p.engine.SameRoot(c.policy.engine, root.ID) {
			return errFolder
		}
	}
	p.savedRoots = saved
	if err := c.applyPolicyLocked(ctx, p); err != nil {
		return err
	}
	r.result.Status = "approved"
	return nil
}

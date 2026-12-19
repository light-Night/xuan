package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"xuan/internal/access"
	"xuan/internal/store"
	"xuan/internal/tools"
)

var errFolder = errors.New("文件夹已更改或不可用，请检查 Mac 目录授权并重新选择")

type ProjectSpec struct {
	Name    string `json:"name"`
	Root    string `json:"root"`
	Path    string `json:"path"`
	Binding string `json:"binding"`
}

func (c *Controller) Folders(d access.Device, root, path string) ([]string, string, error) {
	if !d.Has("read") {
		return nil, "", ErrDenied
	}
	c.mu.Lock()
	p := c.policy
	c.mu.Unlock()
	names, binding, err := p.engine.Folders(root, path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil || p != c.policy {
		return nil, "", errFolder
	}
	return names, binding, nil
}

func folder(project store.Project) tools.Folder {
	return tools.Folder{Root: project.Root, Path: project.Path, Binding: project.Binding}
}

func (p *policy) checkProject(project store.Project) error {
	dir, err := p.engine.OpenFolder(folder(project))
	if err != nil {
		return errFolder
	}
	dir.Close()
	return nil
}

func (c *Controller) Projects(ctx context.Context, d access.Device) ([]store.Project, error) {
	if !d.Has("read") {
		return nil, ErrDenied
	}
	c.mu.Lock()
	p := c.policy
	c.mu.Unlock()
	rows, err := c.store.Projects(ctx)
	if err != nil {
		return nil, err
	}
	available := rows[:0]
	for _, project := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p.checkProject(project) == nil {
			available = append(available, project)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p != c.policy {
		return nil, errFolder
	}
	return available, nil
}

func (c *Controller) CreateProject(ctx context.Context, d access.Device, in ProjectSpec) (store.Project, error) {
	if !d.Has("read") {
		return store.Project{}, ErrDenied
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return store.Project{}, ErrInvalid
	}
	project := store.Project{ID: rand.Text(), Name: name, Root: in.Root, Path: in.Path, Binding: in.Binding}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.policy.checkProject(project); err != nil {
		return store.Project{}, err
	}
	return project, c.store.CreateProject(ctx, project)
}

// Called with c.mu held at both planning and execution. Never accept a
// directory, permission or binding from a task as authority for a project.
func (c *Controller) bindProject(ctx context.Context, d access.Device, t *store.Task, id string) (*tools.Folder, error) {
	if id == "" {
		return nil, nil
	}
	if !d.Has("read") || !slices.Contains(t.Permissions, "read") {
		return nil, ErrDenied
	}
	project, err := c.store.Project(ctx, id)
	if err != nil || !slices.Equal(t.Roots, []string{project.Root}) {
		return nil, ErrDenied
	}
	if err := c.policy.checkProject(project); err != nil {
		return nil, err
	}
	if slices.Contains(t.Permissions, "write") {
		for _, root := range c.policy.Roots {
			if root.ID == project.Root && !root.Writable {
				return nil, ErrDenied
			}
		}
	}
	t.Project = &project
	f := folder(project)
	return &f, nil
}

// Package agent owns the task state machine. Each running task has one writer
// and its own context independent of the initiating HTTP request.
package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"xuan/internal/access"
	"xuan/internal/knowledge"
	"xuan/internal/providers"
	"xuan/internal/store"
	"xuan/internal/tools"
)

var (
	ErrInvalid     = errors.New("参数无效，请检查模型、目录和任务范围")
	ErrDenied      = errors.New("没有权限执行此操作")
	ErrState       = errors.New("任务状态已改变或审批已失效，请刷新")
	errLimit       = errors.New("达到任务执行上限")
	errUnknown     = errors.New("操作结果未知，请检查后再重试")
	errProjectRoot = errors.New("tool: incorrect project root")
)

type Controller struct {
	Knowledge   *knowledge.Store
	Check       func(context.Context, string) (access.Device, error)
	store       *store.Store
	dir         string
	modelMu     sync.Mutex // model writers only; Keychain authorization may block
	mu          sync.Mutex
	policy      *policy
	folders     folderRequests
	indexCancel context.CancelFunc
	indexDone   chan struct{}
	jobs        map[string]*job
	closing     bool
	wg          sync.WaitGroup
}

type job struct {
	ctx     context.Context
	cancel  context.CancelFunc
	device  string
	policy  *policy
	workdir *tools.Folder
	// Guarded by Controller.mu. The approval is immutable once published.
	approval *store.Approval
	cloud    chan bool
}

type Spec struct {
	Prompt      string   `json:"prompt"`
	Model       string   `json:"model"`
	ParentID    string   `json:"parentId"`
	ProjectID   string   `json:"projectId"`
	LocalOnly   bool     `json:"localOnly"`
	Permissions []string `json:"permissions"`
	Roots       []string `json:"roots"`
	UseMemory   bool     `json:"useMemory"`
}

// Sharing a chat never conveys access to material from a higher grant.
func Visible(d access.Device, t store.Task) bool {
	for _, name := range t.Permissions {
		if !d.Has(name) {
			return false
		}
	}
	return d.Has("chat") && (!t.UseMemory || d.Has("memory"))
}

func (p *policy) selectModel(d access.Device, t store.Task) (providers.Selection, error) {
	if !Visible(d, t) {
		return providers.Selection{}, ErrDenied
	}
	for _, id := range t.Roots {
		if p.paths[id] == "" {
			return providers.Selection{}, ErrInvalid
		}
	}
	for _, name := range t.Permissions {
		if t.LocalOnly && slices.Contains([]string{"network", "command", "mcp", "cloud"}, name) {
			return providers.Selection{}, ErrDenied
		}
	}
	return p.router.Route(providers.Request{
		LocalOnly: t.LocalOnly || !d.Has("cloud"), ModelID: t.Model, Tools: p.definitions(t),
		ContextTokens: len([]rune(t.Prompt)) + 512,
	})
}

func (c *Controller) Plan(ctx context.Context, d access.Device, in Spec) (store.Task, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || len(prompt) > 64<<10 || len(in.Permissions) > 8 || len(in.Roots) > 128 {
		return store.Task{}, ErrInvalid
	}
	t := store.Task{
		ID: rand.Text(), DeviceID: d.ID, ParentID: in.ParentID, CreatedAt: time.Now().UTC(), Status: "planned",
		Prompt: prompt, Model: in.Model, LocalOnly: in.LocalOnly, UseMemory: in.UseMemory,
		Permissions: append([]string{}, in.Permissions...), Roots: append([]string{}, in.Roots...),
		Citations: []store.Citation{},
	}
	if t.ParentID != "" {
		prev, err := c.store.Get(ctx, t.ParentID)
		if err != nil || prev.Status != "completed" || !Visible(d, prev) {
			return store.Task{}, ErrDenied
		}
		parentProject := ""
		if prev.Project != nil {
			parentProject = prev.Project.ID
		}
		if in.ProjectID != "" && in.ProjectID != parentProject {
			return store.Task{}, ErrDenied
		}
		in.ProjectID = parentProject
		// Prevent a continuation with weaker grants from making protected
		// history visible to another device.
		for _, name := range prev.Permissions {
			if !slices.Contains(t.Permissions, name) {
				return store.Task{}, ErrDenied
			}
		}
		if prev.UseMemory && !t.UseMemory {
			return store.Task{}, ErrDenied
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.bindProject(ctx, d, &t, in.ProjectID); err != nil {
		return store.Task{}, err
	}
	selected, err := c.policy.selectModel(d, t)
	if err != nil {
		return store.Task{}, err
	}
	t.Model, t.Reason = selected.ID, selected.Reason
	// Draft from the stated goal and granted capabilities only. In particular
	// do not retrieve documents or send a prompt just to generate a plan.
	first, _, _ := strings.Cut(prompt, "\n")
	if runes := []rune(first); len(runes) > 48 {
		first = string(runes[:48]) + "…"
	}
	t.Steps = []string{"明确目标：" + first}
	if t.UseMemory {
		t.Steps = append(t.Steps, "参考已确认的记忆")
	}
	if slices.Contains(t.Permissions, "read") && len(t.Roots) > 0 {
		t.Steps = append(t.Steps, "检索已选目录并核对来源")
	}
	definitions := c.policy.definitions(t)
	if len(definitions) > 0 {
		names := make([]string, len(definitions))
		for i, tool := range definitions {
			names[i] = tool.Name
		}
		t.Steps = append(t.Steps, "按需使用已选工具（"+strings.Join(names, "、")+"），敏感操作先确认")
	}
	t.Steps = append(t.Steps, "整理结果并回答")
	err = c.store.Save(&t, "planned", string(selected.Kind)+" / "+selected.ID+" · "+t.Reason)
	return t, err
}

func (c *Controller) Run(ctx context.Context, d access.Device, id string, steps []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if t.DeviceID != d.ID {
		return ErrDenied
	}
	if c.closing || t.Status != "planned" || len(c.jobs) >= 8 {
		return ErrState
	}
	if steps != nil {
		if len(steps) == 0 || len(steps) > 24 {
			return ErrInvalid
		}
		for _, s := range steps {
			if strings.TrimSpace(s) == "" || len(s) > 2048 {
				return ErrInvalid
			}
		}
		t.Steps = steps
	}
	var workdir *tools.Folder
	if t.Project != nil {
		workdir, err = c.bindProject(ctx, d, &t, t.Project.ID)
		if err != nil {
			return err
		}
	}
	if _, err := c.policy.selectModel(d, t); err != nil {
		return err
	}
	if _, err := c.Check(ctx, d.ID); err != nil {
		return ErrDenied
	}
	t.Status = "running"
	if err := c.store.Save(&t, "running", "开始执行已确认的计划"); err != nil {
		return err
	}
	run, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	j := &job{ctx: run, cancel: cancel, device: d.ID, policy: c.policy, workdir: workdir}
	c.jobs[id] = j
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer cancel()
		err := c.execute(j, &t)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.jobs, id)
		t.Approval = nil
		switch {
		case c.closing:
			t.Status, t.Error = "interrupted", "服务已停止，外部操作结果可能未知"
		case errors.Is(j.ctx.Err(), context.Canceled):
			t.Status, t.Error = "stopped", "任务已停止；已执行的外部操作无法撤回"
		case err != nil:
			t.Status, t.Error = "failed", SafeError(err)
		default:
			t.Status = "completed"
		}
		if errors.Is(err, errUnknown) {
			t.Error = errUnknown.Error()
		}
		if err := c.store.Save(&t, t.Status, strings.TrimSpace(t.Status+" "+t.Error)); err != nil {
			log.Print("could not persist final task state")
		}
	}()
	return nil
}

func (c *Controller) Stop(ctx context.Context, d access.Device, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if t.DeviceID != d.ID {
		return ErrDenied
	}
	if j := c.jobs[id]; j != nil {
		j.cancel()
		return nil
	}
	if t.Status != "planned" {
		return ErrState
	}
	t.Status = "stopped"
	return c.store.Save(&t, "stopped", "计划已取消")
}

func (c *Controller) Revoke(device string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.folders.byDevice, device)
	for _, j := range c.jobs {
		if j.device == device {
			j.cancel()
		}
	}
}

func (c *Controller) Close() {
	c.mu.Lock()
	c.closing = true
	for _, j := range c.jobs {
		j.cancel()
	}
	c.stopIndex()
	c.mu.Unlock()
	c.wg.Wait()
}

func (c *Controller) AttachApproval(d access.Device, t *store.Task) {
	if t.Status != "waiting" || t.DeviceID != d.ID {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if j := c.jobs[t.ID]; j != nil && j.ctx.Err() == nil {
		t.Approval = j.approval
	}
}

func (c *Controller) wait(j *job, t *store.Task, a store.Approval, cloud chan bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if j.ctx.Err() != nil {
		return j.ctx.Err()
	}
	j.approval, j.cloud = &a, cloud
	t.Status = "waiting"
	return c.store.Save(t, "waiting", a.Kind+" · 等待确认")
}

func (c *Controller) Decide(ctx context.Context, d access.Device, id, approval string, allow bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.jobs[id]
	if j == nil || j.ctx.Err() != nil || j.approval == nil || j.approval.ID != approval || !time.Now().Before(j.approval.ExpiresAt) {
		return ErrState
	}
	if j.device != d.ID {
		return ErrDenied
	}
	if _, err := c.Check(ctx, d.ID); err != nil {
		return ErrDenied
	}
	t, err := c.store.Get(ctx, id)
	if err != nil {
		return err
	}
	t.Status = "running"
	kind := "denied"
	if allow {
		kind = "approved"
	}
	// Record the decision before allowing an operation with side effects.
	if err := c.store.Save(&t, kind, j.approval.Kind+" · "+kind); err != nil {
		j.cancel()
		return err
	}
	j.approval = nil
	if j.cloud != nil {
		j.cloud <- allow
		return nil
	}
	return j.policy.engine.Decide(d.ID, id, approval, allow)
}

// Never reflect raw transport errors, paths, model output or tool arguments
// into audit records, the log or the browser's error response.
func SafeError(err error) string {
	if errors.Is(err, providers.ErrProtocol) {
		return providers.SafeProtocolError(err)
	}
	for _, safe := range []error{
		ErrInvalid, ErrDenied, ErrState, errFolder, errFolderBusy, errLimit, errUnknown, context.DeadlineExceeded,
		providers.ErrConfig, providers.ErrRequest, providers.ErrUnavailable, providers.ErrCapabilities,
		providers.ErrLocalOnly, providers.ErrConsent, providers.ErrKeychain, providers.ErrUpstream,
		errProjectRoot, tools.ErrPath, tools.ErrDenied, tools.ErrInvalid, tools.ErrExpired, tools.ErrChanged, tools.ErrLimit, tools.ErrFailed,
		knowledge.ErrInvalid, knowledge.ErrNotFound,
	} {
		if errors.Is(err, safe) {
			return safe.Error()
		}
	}
	return "操作失败，请检查本机服务与配置"
}

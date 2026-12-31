// Package agent owns the task state machine. Each running task has one writer
// and its own context independent of the initiating HTTP request.
package agent

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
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
	errEmptyAnswer = errors.New("模型未返回内容，请重试")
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
	schedCancel context.CancelFunc
	jobs        map[string]*job
	budget      time.Duration
	closing     bool
	wg          sync.WaitGroup
}

type job struct {
	ctx     context.Context
	cancel  context.CancelFunc
	budget  *budget // guarded by Controller.mu
	device  string
	policy  *policy
	workdir *tools.Folder
	// Guarded by Controller.mu. The approval is immutable once published.
	approval *store.Approval
	cloud    chan bool
}

type Spec struct {
	Prompt      string             `json:"prompt"`
	Attachments []store.Attachment `json:"attachments,omitempty"`
	Model       string             `json:"model"`
	ParentID    string             `json:"parentId"`
	ProjectID   string             `json:"projectId"`
	LocalOnly   bool               `json:"localOnly"`
	Permissions []string           `json:"permissions"`
	Roots       []string           `json:"roots"`
	UseMemory   bool               `json:"useMemory"`
	Fast        bool               `json:"fast,omitempty"`
	Compact     bool               `json:"compact,omitempty"`
	CarryFrom   string             `json:"carryFrom,omitempty"`
	SkillID     string             `json:"skillId,omitempty"`
	AutoRun     bool               `json:"autoRun,omitempty"`
}

// Attachments are the user's own material, so they need no grant of their own;
// the limits keep one turn from swallowing the whole context budget.
const (
	maxAttachments      = 8
	maxAttachmentBytes  = 64 << 10
	maxAttachmentsBytes = 128 << 10
)

// Only plain text is accepted for now; images and documents stay out of scope.
func cleanAttachments(in []store.Attachment) ([]store.Attachment, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxAttachments {
		return nil, ErrInvalid
	}
	out := make([]store.Attachment, 0, len(in))
	total := 0
	for _, a := range in {
		name := strings.TrimSpace(a.Name)
		if name == "" || len([]rune(name)) > 64 || strings.ContainsAny(name, "\r\n") {
			return nil, ErrInvalid
		}
		if a.Text == "" || len(a.Text) > maxAttachmentBytes || strings.ContainsRune(a.Text, 0) {
			return nil, ErrInvalid
		}
		total += len(a.Text)
		if total > maxAttachmentsBytes {
			return nil, ErrInvalid
		}
		out = append(out, store.Attachment{Name: name, Text: a.Text})
	}
	return out, nil
}

func buildInitialPlan(t store.Task) []store.PlanStep {
	plan := []store.PlanStep{{ID: "prepare", Title: "分析需求与规划执行", Status: "pending"}}
	if t.Compact {
		return append(plan, condenseStep())
	}
	if t.CarryFrom != "" {
		plan = append(plan, condenseStep())
	}
	if t.Skill != nil {
		plan = append(plan, store.PlanStep{ID: "skill", Title: "应用技能：" + t.Skill.Name, Status: "pending"})
	}
	if t.UseMemory {
		plan = append(plan, store.PlanStep{ID: "memory", Title: "结合已确认的长期记忆", Status: "pending"})
	}
	if !t.Fast && slices.Contains(t.Permissions, "read") && len(t.Roots) > 0 {
		title := "检索已选目录内容"
		if t.Project != nil {
			title = "检索项目资料"
		}
		plan = append(plan, store.PlanStep{ID: "retrieval", Title: title, Status: "pending"})
	}
	plan = append(plan, store.PlanStep{ID: "answer", Title: "思考并生成结果", Status: "pending"})
	return plan
}

func setPlanStep(t *store.Task, id, status, detail string) {
	for i := range t.Plan {
		if t.Plan[i].ID == id {
			t.Plan[i].Status = status
			if detail != "" {
				t.Plan[i].Detail = detail
			}
			return
		}
	}
}

func insertPlanStepBeforeAnswer(t *store.Task, step store.PlanStep) {
	idx := slices.IndexFunc(t.Plan, func(s store.PlanStep) bool { return s.ID == "answer" })
	if idx < 0 {
		t.Plan = append(t.Plan, step)
		return
	}
	t.Plan = slices.Insert(t.Plan, idx, step)
}

func markWaitingStep(t *store.Task, kind string) {
	for i := len(t.Plan) - 1; i >= 0; i-- {
		if t.Plan[i].Status == "running" {
			t.Plan[i].Status = "waiting"
			if kind == "cloud" {
				t.Plan[i].Detail = "等待确认发送至云端"
			} else {
				t.Plan[i].Detail = "等待操作审批"
			}
			return
		}
	}
}

func resolveWaitingStep(t *store.Task, allow bool) {
	for i := len(t.Plan) - 1; i >= 0; i-- {
		if t.Plan[i].Status == "waiting" {
			if allow {
				t.Plan[i].Status = "running"
				t.Plan[i].Detail = "已批准，继续执行"
			} else {
				t.Plan[i].Status = "failed"
				t.Plan[i].Detail = "已拒绝"
			}
			return
		}
	}
}

func finalizePlan(t *store.Task) {
	for i := range t.Plan {
		switch t.Status {
		case "completed":
			if t.Plan[i].Status == "pending" || t.Plan[i].Status == "running" || t.Plan[i].Status == "waiting" {
				t.Plan[i].Status = "completed"
			}
		case "stopped", "interrupted":
			if t.Plan[i].Status == "running" || t.Plan[i].Status == "waiting" {
				t.Plan[i].Status = "stopped"
			}
		case "failed":
			if t.Plan[i].Status == "running" || t.Plan[i].Status == "waiting" {
				t.Plan[i].Status = "failed"
			}
		}
	}
}

func cloneTask(t store.Task) store.Task {
	t.Permissions = slices.Clone(t.Permissions)
	t.Roots = slices.Clone(t.Roots)
	t.Attachments = slices.Clone(t.Attachments)
	t.Steps = slices.Clone(t.Steps)
	t.Plan = slices.Clone(t.Plan)
	t.Citations = slices.Clone(t.Citations)
	if t.Skill != nil {
		s := *t.Skill
		s.Keywords = slices.Clone(s.Keywords)
		t.Skill = &s
	}
	if t.Usage != nil {
		u := *t.Usage
		t.Usage = &u
	}
	return t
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
		ContextTokens: estimateTokens(t.Prompt) + attachmentTokens(t.Attachments) + 512,
	})
}

func (c *Controller) Plan(ctx context.Context, d access.Device, in Spec) (store.Task, error) {
	return c.createTask(ctx, d, in, false)
}

func (c *Controller) Start(ctx context.Context, d access.Device, in Spec) (store.Task, error) {
	return c.createTask(ctx, d, in, in.AutoRun)
}

func (c *Controller) createTask(ctx context.Context, d access.Device, in Spec, autoRun bool) (store.Task, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || len(prompt) > 64<<10 || len(in.Permissions) > 8 || len(in.Roots) > 128 {
		return store.Task{}, ErrInvalid
	}
	attachments, err := cleanAttachments(in.Attachments)
	if err != nil {
		return store.Task{}, err
	}
	t := store.Task{
		ID: rand.Text(), DeviceID: d.ID, ParentID: in.ParentID, CreatedAt: time.Now().UTC(), Status: "planned",
		Prompt: prompt, Attachments: attachments, Model: in.Model, LocalOnly: in.LocalOnly, UseMemory: in.UseMemory, Fast: in.Fast,
		Compact: in.Compact, CarryFrom: in.CarryFrom,
		Permissions: append([]string{}, in.Permissions...), Roots: append([]string{}, in.Roots...),
		Citations: []store.Citation{},
	}
	if t.ParentID != "" && t.CarryFrom != "" || t.Compact && t.ParentID == "" {
		return store.Task{}, ErrInvalid
	}
	if source := cmp.Or(t.ParentID, t.CarryFrom); source != "" {
		prev, err := c.store.Get(ctx, source)
		if err != nil || !Visible(d, prev) {
			return store.Task{}, ErrDenied
		}
		// A new conversation may also pick up from a turn that failed, for
		// example because its context no longer fits the model.
		if prev.Status != "completed" && (t.ParentID != "" || !slices.Contains([]string{"failed", "stopped", "interrupted"}, prev.Status)) {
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
	if !t.Compact {
		skill, err := c.resolveSkill(ctx, in.SkillID, prompt)
		if err != nil {
			return store.Task{}, err
		}
		t.Skill = skill
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	workdir, err := c.bindProject(ctx, d, &t, in.ProjectID)
	if err != nil {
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
	if t.Skill != nil {
		t.Steps = append(t.Steps, "应用技能："+t.Skill.Name)
	}
	if len(attachments) > 0 {
		t.Steps = append(t.Steps, fmt.Sprintf("参考 %d 个附件", len(attachments)))
	}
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
	if t.Compact {
		t.Steps = []string{"整理此前对话要点"}
	}
	t.Plan = buildInitialPlan(t)
	if !autoRun {
		err = c.store.Save(&t, "planned", string(selected.Kind)+" / "+selected.ID+" · "+t.Reason)
		return t, err
	}
	if c.closing || len(c.jobs) >= 8 {
		return store.Task{}, ErrState
	}
	if _, err := c.Check(ctx, d.ID); err != nil {
		return store.Task{}, ErrDenied
	}
	t.Status = "running"
	setPlanStep(&t, "prepare", "running", "")
	if err := c.store.Save(&t, "running", string(selected.Kind)+" / "+selected.ID+" · "+t.Reason); err != nil {
		return store.Task{}, err
	}
	snapshot := cloneTask(t)
	c.launchLocked(cloneTask(t), d.ID, workdir,
		c.policy.MemoryAutoSuggestEnabled() && d.Has("memory") && !t.Fast && !t.Compact)
	return snapshot, nil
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
	if len(t.Plan) == 0 {
		t.Plan = buildInitialPlan(t)
	}
	t.Status = "running"
	setPlanStep(&t, "prepare", "running", "")
	if err := c.store.Save(&t, "running", "开始执行已确认的计划"); err != nil {
		return err
	}
	c.launchLocked(cloneTask(t), d.ID, workdir,
		c.policy.MemoryAutoSuggestEnabled() && d.Has("memory") && !t.Fast && !t.Compact)
	return nil
}

func (c *Controller) launchLocked(t store.Task, deviceID string, workdir *tools.Folder, suggest bool) {
	id := t.ID
	run, cancel, budget := withBudget(context.Background(), c.budget)
	j := &job{ctx: run, cancel: cancel, budget: budget, device: deviceID, policy: c.policy, workdir: workdir}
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
		case err != nil && timedOut(j.ctx):
			t.Status, t.Error = "failed", SafeError(context.DeadlineExceeded)
		case j.ctx.Err() != nil && !timedOut(j.ctx):
			t.Status, t.Error = "stopped", "任务已停止；已执行的外部操作无法撤回"
		case err != nil:
			t.Status, t.Error = "failed", SafeError(err)
		default:
			t.Status = "completed"
		}
		if errors.Is(err, errUnknown) {
			t.Error = errUnknown.Error()
		}
		finalizePlan(&t)
		if err := c.store.Save(&t, t.Status, strings.TrimSpace(t.Status+" "+t.Error)); err != nil {
			log.Print("could not persist final task state")
		}
		if suggest && t.Status == "completed" {
			c.suggestMemories(t.ID, t.Prompt)
		}
	}()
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

func (c *Controller) DeleteTasks(ctx context.Context, d access.Device, ids []string, includeThread bool) ([]string, error) {
	if !d.Has("chat") {
		return nil, ErrDenied
	}
	if len(ids) == 0 || len(ids) > 256 {
		return nil, ErrInvalid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return nil, ErrState
	}
	all, _, err := c.store.List(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]store.Task, len(all))
	children := make(map[string][]string)
	for _, t := range all {
		byID[t.ID] = t
		if t.ParentID != "" {
			children[t.ParentID] = append(children[t.ParentID], t.ID)
		}
	}
	targets := make(map[string]bool)
	collectSubtree := func(root string) {
		stack := []string{root}
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if targets[cur] {
				continue
			}
			targets[cur] = true
			stack = append(stack, children[cur]...)
		}
	}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return nil, ErrInvalid
		}
		t, ok := byID[id]
		if !ok || !Visible(d, t) {
			return nil, sql.ErrNoRows
		}
		start := id
		if includeThread {
			visited := map[string]bool{start: true}
			for cur := t; cur.ParentID != ""; {
				parent, ok := byID[cur.ParentID]
				if !ok || visited[parent.ID] {
					break
				}
				visited[parent.ID] = true
				start = parent.ID
				cur = parent
			}
		}
		collectSubtree(start)
	}
	deleted := make([]string, 0, len(targets))
	for id := range targets {
		t := byID[id]
		if !Visible(d, t) {
			return nil, ErrDenied
		}
		if c.jobs[id] != nil || t.Status == "running" || t.Status == "waiting" {
			return nil, ErrState
		}
		deleted = append(deleted, id)
	}
	slices.Sort(deleted)
	if err := c.store.DeleteTasks(ctx, deleted); err != nil {
		return nil, err
	}
	return deleted, nil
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
	if c.schedCancel != nil {
		c.schedCancel()
	}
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
	markWaitingStep(t, a.Kind)
	j.budget.pause()
	return c.store.Save(t, "waiting", a.Kind+" · 等待确认")
}

func (c *Controller) Decide(ctx context.Context, d access.Device, id, approval string, allow bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.jobs[id]
	if j == nil || j.ctx.Err() != nil || j.approval == nil || j.approval.ID != approval {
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
	resolveWaitingStep(&t, allow)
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
	j.budget.resume()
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
		ErrInvalid, ErrDenied, ErrState, errFolder, errFolderBusy, errLimit, errEmptyAnswer, errUnknown, context.DeadlineExceeded,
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

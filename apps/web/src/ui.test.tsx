import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'
import { createClient, describeError, type Session, type Skill, type Task } from './api'
import { Composer } from './Composer'
import { Conversation } from './Conversation'
import { ConversationManager } from './ConversationManager'
import { Knowledge, Memories, Skills } from './Library'
import { ModelSettings } from './ModelSettings'
import { Schedules } from './Schedules'
import { buildThreads, getContextStatus, getProjectNewChatState } from './threads'
import { applyEvent } from './useTasks'
import { Workspace } from './Workspace'

const session: Session = {
  csrf: 'test',
  device: { id: 'here', name: 'Phone', permissions: ['chat', 'memory', 'network', 'read', 'cloud'] },
  roots: [{ id: 'notes', name: '笔记' }],
  models: [
    { id: 'on-device', name: '本地', provider: 'ollama', model: 'local', local: true, contextTokens: 8192 },
    { id: 'remote', name: '云端', provider: 'openai', model: 'cloud', local: false, contextTokens: 128000 },
  ],
}

const task: Task = {
  id: '1', parentId: '', deviceId: 'here', prompt: '测试', answer: '', reason: '', error: '',
  status: 'planned', model: 'on-device', localOnly: true, useMemory: false, roots: [], permissions: [],
  steps: ['回答'], approval: null, citations: [], createdAt: '', updatedAt: '',
}

beforeAll(() => {
  // jsdom versions without native dialog support
  HTMLDialogElement.prototype.showModal ??= function () { this.open = true }
  HTMLDialogElement.prototype.close ??= function () { this.open = false }
})

afterEach(() => { cleanup(); vi.unstubAllGlobals() })

it('explains protocol failures with the safe reason and keeps legacy errors readable', () => {
  const prefix = 'invalid or incomplete model stream'
  expect(describeError(prefix)).toBe('模型返回的数据无效或不完整。')
  expect(describeError(`${prefix} [tool_not_declared]`)).toMatch(/未提供的工具.*tool_not_declared/)
  expect(describeError(`${prefix} [missing_done]`)).toMatch(/结束标记.*missing_done/)
  expect(describeError('tool: path not found or wrong type')).toContain('相对路径')
})

it('sends JSON and the CSRF token only on mutations, and clears access on 401', async () => {
  const invalidated = vi.fn()
  const fetcher = vi.fn()
    .mockResolvedValueOnce(Response.json({ ok: true }))
    .mockResolvedValueOnce(Response.json({ error: 'pairing required' }, { status: 401 }))
  vi.stubGlobal('fetch', fetcher)
  const api = createClient(session.csrf, invalidated)
  await api('tasks/1/stop', 'POST')
  const init = fetcher.mock.calls[0][1]
  expect(init.body).toBe('{}')
  expect(init.headers.get('X-CSRF-Token')).toBe('test')
  await expect(api('session')).rejects.toMatchObject({ status: 401 })
  expect(fetcher.mock.calls[1][1].headers.has('X-CSRF-Token')).toBe(false)
  expect(invalidated).toHaveBeenCalledOnce()
})

it('limits task permissions to the device and drops external choices on returning to local mode', async () => {
  const api = vi.fn().mockResolvedValue(task)
  const created = vi.fn()
  render(<Composer api={api} session={session} ready created={created} />)
  fireEvent.click(screen.getByTestId('scope'))
  expect(screen.getByTestId('permission-write')).toHaveProperty('disabled', true)
  expect(screen.getByTestId('permission-network')).toHaveProperty('disabled', true)
  fireEvent.click(screen.getByTestId('local-only'))
  fireEvent.click(screen.getByTestId('permission-network'))
  fireEvent.click(screen.getByTestId('local-only'))
  fireEvent.click(screen.getByTestId('permission-read'))
  fireEvent.click(screen.getByTestId('root-notes'))
  fireEvent.click(screen.getByText('完成'))
  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '测试' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(created).toHaveBeenCalledWith(task))
  expect(api).toHaveBeenCalledWith('tasks', 'POST', {
    prompt: '测试', parentId: '', permissions: ['read'], roots: ['notes'],
    useMemory: false, model: 'on-device', localOnly: true, autoRun: true,
  })
})

it('reads text attachments, rejects binaries and sends them with the task', async () => {
  const api = vi.fn().mockResolvedValue(task)
  const created = vi.fn()
  render(<Composer api={api} session={session} ready created={created} />)
  const picker = screen.getByTestId('attachment-input')
  fireEvent.change(picker, { target: { files: [new File(['读书会每周三'], '笔记.md', { type: 'text/markdown' })] } })
  expect((await screen.findByTestId('attachment-chip')).textContent).toBe('笔记.md')
  fireEvent.change(picker, { target: { files: [new File(['\u0000binary'], 'logo.png')] } })
  await screen.findByText(/不是文本文件/)
  fireEvent.change(picker, { target: { files: [new File([new Uint8Array(64 * 1024 + 1)], '大文件.txt')] } })
  await screen.findByText(/超过 64KB/)
  fireEvent.click(screen.getByLabelText('移除附件 笔记.md'))
  expect(screen.queryByTestId('attachment-chip')).toBeNull()

  fireEvent.change(picker, { target: { files: [new File(['读书会每周三'], '笔记.md', { type: 'text/markdown' })] } })
  await screen.findByTestId('attachment-chip')
  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '看看附件' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(created).toHaveBeenCalledWith(task))
  expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({
    prompt: '看看附件', attachments: [{ name: '笔记.md', text: '读书会每周三' }],
  }))
  expect(screen.queryByTestId('attachment-chip')).toBeNull()
})

it('keeps foreign tasks read-only and does not fetch remote content from answers', () => {
  const foreign = { ...task, deviceId: 'elsewhere', answer: '![x](https://example.org/image)' }
  render(<Conversation task={foreign} tasks={[foreign]} api={vi.fn()} session={session}
    ready created={vi.fn()} open={vi.fn()} />)
  expect(screen.queryByTestId('run')).toBeNull()
  expect(screen.queryByTestId('stop')).toBeNull()
  expect(screen.getByTestId('answer').querySelector('img')).toBeNull()
})

it('explains how to enable project folders without requesting a listing from a chat-only device', () => {
  const api = vi.fn()
  const restricted = { ...session, device: { ...session.device, permissions: ['chat'] } }
  render(<Composer api={api} session={restricted} ready created={vi.fn()} />)
  fireEvent.click(screen.getByText('新建项目'))
  expect(screen.getByRole('dialog').textContent).toContain('读取与检索')
  expect(api.mock.calls.every(call => call[0] === 'skills')).toBe(true)
})

it('discards stale folder results and submits the current folder binding only', async () => {
  const project = { id: 'p', name: '项目', root: 'notes', path: '' }
  const api = vi.fn()
    .mockResolvedValueOnce({ skills: [] })
    .mockResolvedValueOnce({ folders: ['旧目录'], binding: 'initial' })
    .mockReturnValueOnce(new Promise(() => {}))
    .mockResolvedValueOnce({ folders: [], binding: 'current' })
    .mockResolvedValueOnce(project)
    .mockResolvedValueOnce(task)
  render(<Composer api={api} session={session} ready created={vi.fn()} />)
  fireEvent.click(screen.getByText('新建项目'))
  fireEvent.change(screen.getByLabelText('项目名称'), { target: { value: '项目' } })
  fireEvent.click(screen.getByText('笔记'))
  fireEvent.click(await screen.findByText('旧目录'))
  expect(screen.getByText('创建并使用')).toHaveProperty('disabled', true)
  fireEvent.click(screen.getByText('笔记'))
  await screen.findByText(/没有子文件夹/)
  fireEvent.click(screen.getByText('创建并使用'))
  await screen.findByText('切回普通会话')
  expect(api).toHaveBeenCalledWith('projects', 'POST', { name: '项目', root: 'notes', path: '', binding: 'current' })
  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '测试' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({
    projectId: 'p', roots: ['notes'], permissions: ['read'],
  })))
})

it('binds a decision to the current approval and keeps it pending until decided', async () => {
  const api = vi.fn().mockResolvedValue({ ok: true })
  const approval = { id: 'a', kind: 'write', summary: '保存', detail: '+ 文件内容' }
  const waiting = { ...task, status: 'waiting' as const, approval }
  const props = { api, session, tasks: [waiting], ready: true, created: vi.fn(), open: vi.fn() }
  render(<Conversation task={waiting} {...props} />)
  expect(screen.getByTestId('approve')).toHaveProperty('disabled', false)
  fireEvent.click(screen.getByTestId('deny'))
  expect(api).toHaveBeenCalledWith('tasks/1/approve', 'POST', { id: 'a', allow: false })
  await waitFor(() => expect(screen.getByTestId('deny')).toHaveProperty('disabled', false))
})

it('requires inherited permissions and explicitly continues a completed task', async () => {
  const api = vi.fn().mockResolvedValue(task)
  const parent = { ...task, status: 'completed' as const, permissions: ['read'], roots: ['notes'], useMemory: true }
  const created = vi.fn()
  render(<Composer api={api} session={session} ready created={created} parent={parent} />)
  fireEvent.click(screen.getByTestId('scope'))
  expect(screen.getByTestId('permission-read')).toHaveProperty('disabled', true)
  expect(screen.getByTestId('use-memory')).toHaveProperty('disabled', true)
  fireEvent.click(screen.getByText('完成'))
  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '请继续' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(created).toHaveBeenCalledOnce())
  expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({
    parentId: task.id, prompt: '请继续', permissions: ['read'], roots: ['notes'], useMemory: true,
  }))
})

it('applies deltas in place and replaces the streamed text with the final snapshot', () => {
  const other = { ...task, id: '2' }
  const partial = applyEvent([other, task], { type: 'delta', taskId: '1', seq: 2, text: '增量' })
  expect(partial[1].answer).toBe('增量')
  const done = { ...task, status: 'completed' as const, answer: '完整' }
  const final = applyEvent(partial, { type: 'task', taskId: '1', seq: 3, task: done })
  expect(final).toEqual([other, done])
})

it('creates, edits and deletes explicit memories', async () => {
  const api = vi.fn()
    .mockResolvedValueOnce({ memories: [] })
    .mockResolvedValueOnce({ candidates: [] })
    .mockResolvedValueOnce({ id: '1', text: '简短回答' })
    .mockResolvedValueOnce({ id: '1', text: '提供示例' })
    .mockResolvedValueOnce({ ok: true })
  render(<Memories api={api} session={session} />)
  await screen.findByText('还没有保存的记忆')
  fireEvent.click(screen.getByText('添加记忆'))
  for (const text of ['简短回答', '提供示例']) {
    if (text === '提供示例') fireEvent.click(screen.getByText('编辑'))
    fireEvent.change(screen.getByLabelText('记忆内容'), { target: { value: text } })
    fireEvent.click(screen.getByText('保存记忆'))
    await screen.findByText(text)
  }
  fireEvent.click(screen.getByText('删除'))
  fireEvent.click(screen.getByText('确认删除'))
  await screen.findByText('还没有保存的记忆')
  expect(api.mock.calls).toEqual([
    ['memories'], ['memory-candidates'], ['memories', 'POST', { text: '简短回答' }],
    ['memories/1', 'PUT', { text: '提供示例' }], ['memories/1', 'DELETE'],
  ])
})

it('confirms suggested memory candidates only after the user approves', async () => {
  const api = vi.fn()
    .mockResolvedValueOnce({ memories: [] })
    .mockResolvedValueOnce({
      candidates: [{ id: 'c1', taskId: 't1', text: '记住我习惯用中文回答', createdAt: '2026-12-20T01:00:00Z', status: 'pending' }],
    })
    .mockResolvedValueOnce({ id: '1', text: '记住我习惯用中文回答' })
  render(<Memories api={api} session={session} />)
  await screen.findByText('记住我习惯用中文回答')
  fireEvent.click(screen.getByText('记住'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('memory-candidates/c1', 'POST', { confirm: true }))
  await waitFor(() => expect(screen.queryByText('记住')).toBeNull())
  expect(screen.getByText('记住我习惯用中文回答')).toBeTruthy()
})

it('searches only the selected directory and renders citation provenance', async () => {
  const api = vi.fn().mockResolvedValue({
    citations: [{ root: 'notes', path: 'ideas.md', paragraph: 3, text: '例子' }],
  })
  render(<Knowledge api={api} session={session} />)
  fireEvent.change(screen.getByLabelText('检索目录'), { target: { value: 'notes' } })
  fireEvent.change(screen.getByLabelText('知识库关键词'), { target: { value: '1&2' } })
  fireEvent.click(screen.getByText('搜索'))
  await screen.findByText('例子')
  expect(api).toHaveBeenCalledWith('search?q=1%262&root=notes')
  expect(screen.getByRole('heading').textContent).toContain('笔记 / ideas.md')
  expect(screen.getByText(/第 3 段/)).toBeTruthy()
})

it('groups multi-turn tasks into one thread, applies deleted events, and gates new project chats by context', () => {
  const project = { id: 'p1', name: '水墨项目', root: 'notes', path: 'ink' }
  const t1: Task = {
    ...task, id: 't1', parentId: '', prompt: '第一轮问题', answer: '第一轮回答',
    status: 'completed', project, createdAt: '2026-12-20T01:00:00Z', updatedAt: '2026-12-20T01:00:10Z',
    usage: { promptTokens: 500, completionTokens: 200, totalTokens: 700, contextTokens: 700 },
  }
  const t2: Task = {
    ...task, id: 't2', parentId: 't1', prompt: '第二轮追问', answer: '第二轮回答',
    status: 'completed', project, createdAt: '2026-12-20T01:05:00Z', updatedAt: '2026-12-20T01:05:10Z',
    usage: { promptTokens: 900, completionTokens: 300, totalTokens: 1200, contextTokens: 1200 },
  }
  const threads = buildThreads([t2, t1])
  expect(threads).toHaveLength(1)
  expect(threads[0].turns.map(t => t.id)).toEqual(['t1', 't2'])
  expect(threads[0].title).toBe('第一轮问题')
  expect(threads[0].totalTokens).toBe(1900)

  const healthy = getContextStatus(threads[0], session)
  expect(healthy.level).toBe('ok')
  expect(getProjectNewChatState(threads, session).allowed).toBe(false)

  const fullTurn: Task = { ...t2, usage: { promptTokens: 7500, completionTokens: 500, totalTokens: 8000, contextTokens: 8000 } }
  const fullThreads = buildThreads([fullTurn, t1])
  expect(getContextStatus(fullThreads[0], session).level).toBe('full')
  expect(getProjectNewChatState(fullThreads, session).allowed).toBe(true)

  const afterDelete = applyEvent([t2, t1], { type: 'deleted', taskId: 't2', seq: 4 })
  expect(afterDelete.map(t => t.id)).toEqual(['t1'])
})

it('renders multi-turn conversation in one thread, guides new project chat when context is full, and supports deletion', async () => {
  const project = { id: 'p1', name: '设计方案', root: 'notes', path: '' }
  const t1: Task = {
    ...task, id: 't1', parentId: '', prompt: '首轮问题', answer: '首轮答案',
    status: 'completed', project, permissions: ['read'], roots: ['notes'],
    createdAt: '2026-12-20T01:00:00Z', updatedAt: '2026-12-20T01:00:10Z',
  }
  const t2: Task = {
    ...task, id: 't2', parentId: 't1', prompt: '第二轮问题', answer: '第二轮答案',
    status: 'completed', project, permissions: ['read'], roots: ['notes'],
    createdAt: '2026-12-20T01:02:00Z', updatedAt: '2026-12-20T01:02:10Z',
    usage: { promptTokens: 7400, completionTokens: 600, totalTokens: 8000, contextTokens: 8000 },
  }
  const api = vi.fn().mockResolvedValue({ deleted: ['t1', 't2'] })
  const onDelete = vi.fn()
  const onNewChat = vi.fn()
  const created = vi.fn()
  const open = vi.fn()
  render(<Conversation task={t2} tasks={[t2, t1]} api={api} session={session} ready
    created={created} open={open} onDelete={onDelete} onNewChat={onNewChat} />)

  expect(screen.getByText('首轮问题')).toBeTruthy()
  expect(screen.getByText('第二轮问题')).toBeTruthy()
  expect(screen.getAllByTestId('project-context')).toHaveLength(1)
  expect(screen.getByTestId('context-banner')).toBeTruthy()

  fireEvent.click(screen.getByTestId('new-project-chat'))
  expect(onNewChat).toHaveBeenCalledWith(project, t2, undefined)

  fireEvent.click(screen.getByText('压缩并继续'))
  await waitFor(() => expect(created).toHaveBeenCalled())
  expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({
    parentId: 't2', compact: true, autoRun: true, permissions: ['read'], roots: ['notes'],
  }))

  fireEvent.click(screen.getByTestId('delete-thread'))
  fireEvent.click(screen.getByTestId('confirm-delete-thread'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('tasks/t2?thread=1', 'DELETE'))
  expect(onDelete).toHaveBeenCalledWith(['t1', 't2'])
  expect(open).toHaveBeenCalledWith()
})

it('starts a new project chat from a failed turn with the previous prompt and task carried', () => {
  const project = { id: 'p1', name: '知识库整理', root: 'notes', path: '' }
  const failed: Task = {
    ...task, id: 'f1', prompt: '帮我完善 pg 库常用命令', status: 'failed',
    error: 'tool: approval expired', project, permissions: ['read'], roots: ['notes'],
  }
  const onNewChat = vi.fn()
  render(<Conversation task={failed} tasks={[failed]} api={vi.fn().mockResolvedValue({ ok: true })}
    session={session} ready created={vi.fn()} open={vi.fn()} onNewChat={onNewChat} />)
  fireEvent.click(screen.getByText('在项目下发起新对话'))
  expect(onNewChat).toHaveBeenCalledWith(project, failed, '帮我完善 pg 库常用命令')
})

it('guides users to continue an existing project conversation when context is sufficient', () => {
  const project = { id: 'p1', name: '设计方案', root: 'notes', path: '' }
  const existing: Task = {
    ...task, id: 't1', prompt: '现有对话', answer: '回答', status: 'completed', project,
    permissions: ['read'], roots: ['notes'],
    usage: { promptTokens: 300, completionTokens: 100, totalTokens: 400, contextTokens: 400 },
  }
  const threads = buildThreads([existing])
  const open = vi.fn()
  render(<Composer api={vi.fn()} session={session} ready created={vi.fn()}
    initialProject={project} threads={threads} open={open} />)
  expect(screen.getByTestId('project-continue-notice')).toBeTruthy()
  expect(screen.getByTestId('prompt')).toHaveProperty('disabled', true)
  fireEvent.click(screen.getByText('继续原对话'))
  expect(open).toHaveBeenCalledWith(existing)
})

it('filters and batch-deletes conversations in ConversationManager', async () => {
  const project = { id: 'p1', name: '设计方案', root: 'notes', path: '' }
  const t1: Task = { ...task, id: 't1', prompt: '项目会话一', status: 'completed', project }
  const t2: Task = { ...task, id: 't2', prompt: '普通会话一', status: 'completed' }
  const t3: Task = { ...task, id: 't3', prompt: '运行中会话', status: 'running' }
  const threads = buildThreads([t1, t2, t3])
  const api = vi.fn().mockResolvedValue({ deleted: ['t1', 't2'] })
  const onDeleted = vi.fn()
  render(<ConversationManager api={api} session={session} threads={threads}
    open={vi.fn()} onDeleted={onDeleted} close={vi.fn()} />)

  expect(screen.getByLabelText('选择对话：运行中会话')).toHaveProperty('disabled', true)
  fireEvent.click(screen.getByLabelText('选择对话：项目会话一'))
  fireEvent.click(screen.getByLabelText('选择对话：普通会话一'))
  fireEvent.click(screen.getByTestId('batch-delete'))
  fireEvent.click(screen.getByTestId('confirm-batch-delete'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('tasks/delete', 'POST', {
    ids: ['t1', 't2'],
    thread: true,
  }))
  expect(onDeleted).toHaveBeenCalledWith(['t1', 't2'])
})

it('displays token statistics by time range and model inside Settings', async () => {
  const stats = {
    summary: { promptTokens: 1200, completionTokens: 450, totalTokens: 1650, requests: 3, estimatedRequests: 0 },
    byModel: [
      { modelId: 'on-device', modelName: '本地', model: 'local', provider: 'ollama', local: true, promptTokens: 800, completionTokens: 250, totalTokens: 1050, requests: 2 },
      { modelId: 'remote', modelName: '云端', model: 'cloud', provider: 'openai', local: false, promptTokens: 400, completionTokens: 200, totalTokens: 600, requests: 1 },
    ],
    daily: [{ date: '2026-12-21', promptTokens: 1200, completionTokens: 450, totalTokens: 1650, requests: 3 }],
    models: [
      { modelId: 'on-device', modelName: '本地', model: 'local', provider: 'ollama', local: true },
      { modelId: 'remote', modelName: '云端', model: 'cloud', provider: 'openai', local: false },
    ],
  }
  const api = vi.fn().mockResolvedValue(stats)
  render(<ModelSettings api={api} session={session} refresh={vi.fn()} folders={vi.fn()} device={vi.fn()} />)
  fireEvent.click(screen.getByText('Token 统计'))
  await waitFor(() => expect(screen.getByTestId('stats-total').textContent).toBe('1,650'))
  expect(screen.getByTestId('stats-prompt').textContent).toBe('1,200')
  expect(screen.getByTestId('stats-completion').textContent).toBe('450')
  expect(screen.getByTestId('stats-requests').textContent).toBe('3')
  expect(api.mock.calls[0][0]).toMatch(/^stats\/tokens\?from=\d+&to=\d+&tzOffset=/)

  fireEvent.change(screen.getByTestId('stats-model-filter'), { target: { value: 'remote' } })
  await waitFor(() => expect(api.mock.calls.some(call => String(call[0]).includes('model=remote'))).toBe(true))

  fireEvent.click(screen.getByRole('tab', { name: '全部' }))
  await waitFor(() => expect(api.mock.calls.some(call => /^stats\/tokens\?model=remote&tzOffset=/.test(String(call[0])))).toBe(true))
})

it('shows live planning and execution progress without requiring plan confirmation, then collapses on completion', () => {
  const runningTask: Task = {
    ...task,
    status: 'running',
    plan: [
      { id: 'prepare', title: '分析需求与规划执行', status: 'completed' },
      { id: 'retrieval', title: '检索项目资料', status: 'completed', detail: '命中 2 条引用' },
      { id: 'tool-1', title: '读取文件内容', status: 'running' },
      { id: 'answer', title: '思考并生成结果', status: 'pending' },
    ],
  }
  const props = { api: vi.fn(), session, ready: true, created: vi.fn(), open: vi.fn() }
  const { rerender } = render(<Conversation task={runningTask} tasks={[runningTask]} {...props} />)
  expect(screen.queryByTestId('run')).toBeNull()
  expect(screen.getByTestId('execution-plan').tagName).toBe('SECTION')
  expect(screen.getByText('命中 2 条引用')).toBeTruthy()
  expect(screen.getByText('正在读取文件内容…')).toBeTruthy()

  const doneTask: Task = {
    ...runningTask,
    status: 'completed',
    answer: '已完成整理。',
    plan: runningTask.plan!.map(step => ({ ...step, status: 'completed' })),
  }
  rerender(<Conversation task={doneTask} tasks={[doneTask]} {...props} />)
  expect(screen.getByTestId('execution-plan').tagName).toBe('DETAILS')
  expect(screen.getByText('规划与执行 · 4 步已完成')).toBeTruthy()
})

it('defaults project conversations to all available project permissions without manual selection', async () => {
  const fullSession: Session = {
    ...session,
    device: { id: 'here', name: 'Mac', permissions: ['chat', 'read', 'write', 'memory', 'network', 'command', 'mcp', 'cloud'] },
    roots: [{ id: 'notes', name: '资料库', writable: true }],
  }
  const project = { id: 'p1', name: '知识库整理', root: 'notes', path: '我的知识库' }
  const api = vi.fn().mockResolvedValue({ ...task, status: 'running', project })
  const created = vi.fn()
  render(<Composer api={api} session={fullSession} initialProject={project} ready created={created} />)

  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '生成 git 常用命令文档' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(created).toHaveBeenCalledOnce())
  expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({
    projectId: 'p1',
    roots: ['notes'],
    permissions: ['read', 'write'],
    useMemory: true,
    localOnly: true,
    autoRun: true,
  }))

  // Disabling local-only inside a project also pre-enables granted external tools.
  fireEvent.click(screen.getByTestId('scope'))
  fireEvent.click(screen.getByTestId('local-only'))
  expect(screen.getByTestId('permission-network')).toHaveProperty('checked', true)
  expect(screen.getByTestId('permission-command')).toHaveProperty('checked', true)
  expect(screen.getByTestId('permission-mcp')).toHaveProperty('checked', true)
})

it('offers skills through the slash menu, filters them, attaches the chosen skill, and submits its id', async () => {
  const list: Skill[] = [
    { id: 'doc-writer', name: '文档撰写', description: '生成结构化文档', keywords: ['文档'], instructions: '写文档', builtin: true },
    { id: 'c1', name: '竞品分析', description: '对比多个竞品', keywords: ['竞品'], instructions: '做竞品分析', builtin: false },
  ]
  const api = vi.fn()
    .mockResolvedValueOnce({ skills: list })
    .mockResolvedValueOnce(task)
  const created = vi.fn()
  render(<Composer api={api} session={session} ready created={created} />)

  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '/' } })
  const menu = await screen.findByTestId('skill-menu')
  expect(menu.textContent).toContain('文档撰写')
  expect(menu.textContent).toContain('竞品分析')

  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '/竞品' } })
  await waitFor(() => expect(within(screen.getByTestId('skill-menu')).getAllByRole('option')).toHaveLength(1))
  fireEvent.click(within(screen.getByTestId('skill-menu')).getByText('竞品分析'))
  expect(screen.getByTestId('skill-chip').textContent).toContain('竞品分析')
  expect(screen.queryByTestId('skill-menu')).toBeNull()

  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '对比 A 与 B' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(created).toHaveBeenCalledWith(task))
  expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({ skillId: 'c1', prompt: '对比 A 与 B' }))
})

it('creates and deletes custom skills while keeping built-in skills read-only', async () => {
  const builtin: Skill = {
    id: 'doc-writer', name: '文档撰写', description: '生成结构化文档', keywords: ['文档'], instructions: '写文档', builtin: true,
  }
  const api = vi.fn()
    .mockResolvedValueOnce({ skills: [builtin] })
    .mockResolvedValueOnce({ id: 'c1', name: '竞品分析', description: '', keywords: ['竞品', '对比'], instructions: '做竞品分析', builtin: false })
    .mockResolvedValueOnce({ ok: true })
  render(<Skills api={api} session={session} />)

  await screen.findByText('文档撰写')
  expect(screen.getByText('（内置）')).toBeTruthy()
  expect(screen.queryByText('编辑')).toBeNull()

  fireEvent.click(screen.getByText('新建技能'))
  fireEvent.change(screen.getByLabelText('技能名称'), { target: { value: '竞品分析' } })
  fireEvent.change(screen.getByLabelText('触发关键词（用逗号或顿号分隔）'), { target: { value: '竞品、对比' } })
  fireEvent.change(screen.getByLabelText('指令'), { target: { value: '做竞品分析' } })
  fireEvent.click(screen.getByText('保存技能'))
  await screen.findByText('竞品分析')

  fireEvent.click(screen.getByText('删除'))
  fireEvent.click(screen.getByText('确认删除'))
  await waitFor(() => expect(screen.queryByText('竞品分析')).toBeNull())
  expect(api.mock.calls).toEqual([
    ['skills'],
    ['skills', 'POST', { name: '竞品分析', description: '', keywords: ['竞品', '对比'], instructions: '做竞品分析', scaffold: '' }],
    ['skills/c1', 'DELETE'],
  ])
})

it('schedules unattended read-only runs and can run or delete a stored plan', async () => {
  const saved = {
    id: 's1', deviceId: 'here', cron: '0 9 * * *', prompt: '生成日报', model: '', localOnly: true,
    permissions: ['read'], roots: [], unattended: true, enabled: true,
    nextRunAt: '2026-12-31T09:00:00Z', createdAt: '2026-12-31T08:00:00Z',
  }
  const api = vi.fn()
    .mockResolvedValueOnce({ schedules: [] })
    .mockResolvedValueOnce({ projects: [] })
    .mockResolvedValueOnce(saved)
    .mockResolvedValueOnce({ ok: true })
    .mockResolvedValueOnce({ schedules: [saved] })
    .mockResolvedValueOnce({ ok: true })
  render(<Schedules api={api} session={session} />)

  fireEvent.click(await screen.findByText('新建定时任务'))
  // Unattended is the default: external grants stay disabled until it is turned off.
  expect(screen.getByTestId('schedule-permission-network')).toHaveProperty('disabled', true)
  fireEvent.click(screen.getByTestId('schedule-unattended'))
  expect(screen.getByTestId('schedule-permission-network')).toHaveProperty('disabled', false)
  expect(screen.getByTestId('schedule-local-only')).toHaveProperty('disabled', false)
  fireEvent.click(screen.getByTestId('schedule-unattended'))
  expect(screen.getByTestId('schedule-permission-network')).toHaveProperty('disabled', true)

  fireEvent.change(screen.getByLabelText('任务内容'), { target: { value: '生成日报' } })
  fireEvent.click(screen.getByText('保存计划'))
  await screen.findByText('生成日报')
  expect(api).toHaveBeenCalledWith('schedules', 'POST', {
    cron: '0 9 * * *', prompt: '生成日报', model: '', permissions: ['read'], roots: [],
    projectId: '', unattended: true, localOnly: true, enabled: true,
  })

  fireEvent.click(screen.getByText('立即运行'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('schedules/s1/run', 'POST'))

  fireEvent.click(screen.getByText('删除'))
  fireEvent.click(screen.getByText('确认删除'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('schedules/s1', 'DELETE'))
})

it('counts only turns after the latest notes and keeps a conversation usable when compressing fails', () => {
  const turn = (n: number, extra: Partial<Task> = {}): Task => ({
    ...task, id: `n${n}`, parentId: n ? `n${n - 1}` : '', prompt: `问题${n}`, answer: '答', status: 'completed',
    createdAt: new Date(Date.UTC(2026, 11, 20, 1, n)).toISOString(), ...extra,
  })
  const long = Array.from({ length: 12 }, (_, n) => turn(n))
  const status = (turns: Task[]) => getContextStatus(buildThreads([...turns].reverse())[0], session)
  expect(status(long).level).toBe('full')
  const notes = turn(12, { compact: true, summary: '要点' })
  expect(status([...long, notes])).toMatchObject({ level: 'ok', completedTurns: 0 })
  expect(status([...long, notes, turn(13)]).completedTurns).toBe(1)

  const failed = turn(1, { compact: true, status: 'failed', error: 'model unavailable' })
  render(<Conversation task={failed} tasks={[failed, turn(0)]} api={vi.fn()} session={session} ready
    created={vi.fn()} open={vi.fn()} />)
  expect(screen.getByTestId('prompt')).toBeTruthy()
})

it('starts a new conversation with the grants and notes of the previous one', async () => {
  const from: Task = { ...task, id: 'old', prompt: '旧对话', status: 'completed', permissions: ['read'], roots: ['notes'] }
  const api = vi.fn().mockImplementation(async (path: string) => path === 'skills' ? { skills: [] } : task)
  render(<Composer api={api} session={session} initialCarry={from} ready created={vi.fn()} />)
  expect(screen.getByTestId('carry-chip').textContent).toContain('旧对话')
  fireEvent.change(screen.getByTestId('prompt'), { target: { value: '接着做' } })
  fireEvent.click(screen.getByTestId('create'))
  await waitFor(() => expect(api).toHaveBeenCalledWith('tasks', 'POST', expect.objectContaining({
    parentId: '', carryFrom: 'old', permissions: ['read'], roots: ['notes'],
  })))
})

it('keeps a panel opened right after starting a new chat, and closes it on browser navigation', async () => {
  vi.stubGlobal('EventSource', class { close() {} })
  vi.stubGlobal('fetch', vi.fn(async (url: string) => Response.json(
    url.startsWith('/api/tasks') ? { tasks: [{ ...task, status: 'completed', answer: '好的' }], seq: 1 } : {})))
  const navigated = () => new Promise(done => window.addEventListener('hashchange', () => setTimeout(done), { once: true }))
  let event = navigated()
  location.hash = 'task=1'
  await event
  render(<Workspace session={session} refresh={vi.fn()} unpair={vi.fn()} />)
  await screen.findByTestId('answer')
  event = navigated()
  fireEvent.click(screen.getByTestId('new-chat'))
  fireEvent(window, new Event('xuan:manage-models'))
  expect(screen.getByRole('dialog')).toBeTruthy()
  await event
  expect(screen.getByRole('dialog')).toBeTruthy()
  event = navigated()
  location.hash = 'task=1'
  await event
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  location.hash = ''
})

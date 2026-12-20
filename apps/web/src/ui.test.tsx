import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeAll, expect, it, vi } from 'vitest'
import { createClient, describeError, type Session, type Task } from './api'
import { Composer } from './Composer'
import { Conversation } from './Conversation'
import { Knowledge, Memories } from './Library'
import { applyEvent } from './useTasks'

const session: Session = {
  csrf: 'test',
  device: { id: 'here', name: 'Phone', permissions: ['chat', 'memory', 'network', 'read', 'cloud'] },
  roots: [{ id: 'notes', name: '笔记' }],
  models: [
    { id: 'on-device', name: '本地', provider: 'ollama', model: 'local', local: true },
    { id: 'remote', name: '云端', provider: 'openai', model: 'cloud', local: false },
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
    useMemory: false, model: 'on-device', localOnly: true,
  })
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
  expect(api).not.toHaveBeenCalled()
})

it('discards stale folder results and submits the current folder binding only', async () => {
  const project = { id: 'p', name: '项目', root: 'notes', path: '' }
  const api = vi.fn()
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

it('binds a decision to the current approval and disables expired requests', async () => {
  const api = vi.fn().mockResolvedValue({ ok: true })
  const approval = {
    id: 'a', kind: 'write', summary: '保存', detail: '+ 文件内容',
    expiresAt: new Date(Date.now() + 60_000).toISOString(),
  }
  const waiting = { ...task, status: 'waiting' as const, approval }
  const props = { api, session, tasks: [waiting], ready: true, created: vi.fn(), open: vi.fn() }
  const { rerender } = render(<Conversation task={waiting} {...props} />)
  fireEvent.click(screen.getByTestId('deny'))
  expect(api).toHaveBeenCalledWith('tasks/1/approve', 'POST', { id: 'a', allow: false })
  await waitFor(() => expect(screen.getByTestId('deny')).toHaveProperty('disabled', false))
  const expired = { ...approval, id: 'b', expiresAt: new Date(0).toISOString() }
  rerender(<Conversation task={{ ...waiting, approval: expired }} {...props} />)
  expect(screen.getByTestId('approve')).toHaveProperty('disabled', true)
  expect(screen.getByTestId('deny')).toHaveProperty('disabled', true)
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
    ['memories'], ['memories', 'POST', { text: '简短回答' }],
    ['memories/1', 'PUT', { text: '提供示例' }], ['memories/1', 'DELETE'],
  ])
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

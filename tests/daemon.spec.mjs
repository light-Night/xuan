import { expect } from '@playwright/test'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { test, source, summary } from './fixtures/xuan.mjs'

async function pair(request, xuan, permissions) {
  const headers = { Origin: xuan.url }
  async function api(method, path, data) {
    const res = await request.fetch(`${xuan.url}/api/${path}`, { method, headers, data })
    expect(res.ok(), `${method} ${path}: ${res.status()}`).toBe(true)
    return res.json()
  }
  const { code } = xuan.admin('POST', 'invites', {})
  const { id, phrase } = await api('POST', 'pair/start', { code, name: '集成测试' })
  expect(xuan.admin('GET', 'pending').pending[0]).toMatchObject({ id, phrase })
  xuan.admin('POST', 'confirm', { id, allow: true, permissions })
  expect(await api('POST', 'pair/poll', { id })).toEqual({ status: 'approved' })
  const { csrf, device } = await api('GET', 'session')
  headers['X-CSRF-Token'] = csrf
  return { api, device }
}

test('folder requests never accept browser paths, decisions or grants', async ({ request, xuan }) => {
  const { api, device } = await pair(request, xuan, ['chat', 'read'])
  const { csrf } = await api('GET', 'session')
  const headers = { Origin: xuan.url, 'X-CSRF-Token': csrf }
  const post = (data, path = 'api/folder-requests') => request.post(`${xuan.url}/${path}`, { headers, data })
  for (const data of [{ action: 'add', path: xuan.notes }, { action: 'add', writable: true }, { action: 'add', allow: true }]) {
    expect((await post(data)).status()).toBe(400)
  }
  expect((await post({ action: 'write', root: 'notes' })).status()).toBe(403)
  const pending = await api('POST', 'folder-requests', { action: 'revoke', root: 'notes' })
  expect(JSON.stringify(pending)).not.toContain(xuan.notes)
  expect((await post({ id: pending.id, allow: true }, 'admin/folder-request')).status()).toBe(404)
  expect((await api('GET', `folder-requests/${pending.id}`)).status).toBe('pending')
  xuan.admin('POST', 'revoke', { id: device.id })
  expect(xuan.admin('GET', 'folder-request').pending).toBeNull()
  expect(xuan.admin('GET', 'config').roots).toEqual(xuan.config.roots)
})

test('confirmed memory CRUD and Chinese search track the authorized directory', async ({ request, xuan }) => {
  const { api } = await pair(request, xuan, ['chat', 'read', 'memory'])
  const memory = await api('POST', 'memories', { text: '用中文回复' })
  await api('PUT', `memories/${memory.id}`, { text: '用中文列出要点' })
  expect((await api('GET', 'memories')).memories).toMatchObject([
    { id: memory.id, text: '用中文列出要点' },
  ])
  await api('DELETE', `memories/${memory.id}`, {})
  expect((await api('GET', 'memories')).memories).toEqual([])

  const query = 'search?q=' + encodeURIComponent('读书会')
  const hits = (await api('GET', query)).citations
  expect(hits).toContainEqual(expect.objectContaining({
    root: 'notes', path: 'meeting.md', paragraph: 2, text: source,
  }))
  xuan.admin('PUT', 'config', { ...xuan.config, roots: [] })
  expect((await api('GET', query)).citations).toEqual([])
  expect(xuan.model.requests).toHaveLength(0)
})

test('project tools read relative to the selected folder and commands still require approval', async ({ request, xuan }) => {
  const { api } = await pair(request, xuan, ['chat', 'read', 'command'])
  await mkdir(join(xuan.notes, 'spring'))
  await writeFile(join(xuan.notes, 'spring', 'meeting.md'), 'inside project')
  xuan.admin('PUT', 'config', {
    ...xuan.config, commands: [{ name: 'say', path: '/bin/echo', args: ['{text}'] }],
  })
  const folder = { root: 'notes', path: 'spring' }
  const { binding } = await api('POST', 'folders', folder)
  const project = await api('POST', 'projects', { name: 'Spring', ...folder, binding })
  expect(project).toEqual({ ...folder, name: 'Spring', id: expect.any(String) })
  xuan.model.enqueue({ tool: { name: 'read', arguments: { root: 'notes', path: 'meeting.md' } } })
  xuan.model.enqueue({ tool: { name: 'command', arguments: { name: 'say', args: ['test'] } } })
  xuan.model.enqueue({ chunks: ['done'] })
  const task = await api('POST', 'tasks', {
    prompt: 'read then echo', projectId: project.id, roots: ['notes'], permissions: ['read', 'command'], localOnly: false,
  })
  expect(task.project).toEqual(project)
  const path = `tasks/${task.id}`
  await api('POST', `${path}/run`, {})
  await expect.poll(async () => (await api('GET', path)).status).toBe('waiting')
  expect(xuan.model.requests[1].body.messages.at(-1).content).toBe('inside project')
  const { approval } = await api('GET', path)
  expect(approval.kind).toBe('command')
  expect(approval.detail).toContain('工作目录：notes/spring')
  await api('POST', `${path}/approve`, { id: approval.id, allow: true })
  await expect.poll(async () => (await api('GET', path)).status).toBe('completed')
  expect(xuan.model.requests[2].body.messages.at(-1).content).toBe('test\n')
  xuan.admin('PUT', 'config', { ...xuan.config, roots: [] })
  expect(await api('GET', 'projects')).toEqual({ projects: [] })
})

async function proposeWrite(api, xuan) {
  xuan.model.enqueue({
    tool: { name: 'write', arguments: { root: 'notes', path: 'summary.md', content: summary } },
  })
  const task = await api('POST', 'tasks', {
    prompt: '记录读书会安排', model: 'local', localOnly: true,
    roots: ['notes'], permissions: ['read', 'write'],
  })
  const path = `tasks/${task.id}`
  await api('POST', `${path}/run`, { steps: task.steps })
  await expect.poll(async () => (await api('GET', path)).status).toBe('waiting')
  const { approval } = await api('GET', path)
  expect(approval.kind).toBe('write')
  return { path, approval }
}

test('a denied write or a file changed during approval never overwrites local work', async ({ request, xuan }) => {
  const { api } = await pair(request, xuan, ['chat', 'read', 'write'])
  const output = join(xuan.notes, 'summary.md')
  await writeFile(output, '原始文件')
  for (const allow of [false, true]) {
    const { path, approval } = await proposeWrite(api, xuan)
    if (allow) await writeFile(output, '审批期间修改')
    await api('POST', `${path}/approve`, { id: approval.id, allow })
    await expect.poll(async () => (await api('GET', path)).status).toBe('failed')
    expect(await readFile(output, 'utf8')).toBe(allow ? '审批期间修改' : '原始文件')
  }
  expect(xuan.model.requests).toHaveLength(2)
})

test('a crash after an approved write interrupts work without replay', async ({ request, xuan }) => {
  const { api } = await pair(request, xuan, ['chat', 'read', 'write'])
  const output = join(xuan.notes, 'summary.md')
  const { path, approval } = await proposeWrite(api, xuan)
  xuan.model.enqueue({ chunks: ['已写入'], hold: true })
  await api('POST', `${path}/approve`, { id: approval.id, allow: true })
  await expect.poll(async () => (await api('GET', path)).answer).toContain('已写入')
  expect(await readFile(output, 'utf8')).toBe(summary)
  await writeFile(output, '本机独立修改')
  await xuan.crashAndRestart()
  const recovered = await api('GET', path)
  expect(recovered.status).toBe('interrupted')
  expect(recovered.approval).toBeFalsy()
  expect(await readFile(output, 'utf8')).toBe('本机独立修改')
  expect(xuan.model.requests).toHaveLength(2)
})

test('revoking the initiating browser cancels the upstream model', async ({ request, xuan }) => {
  const { api, device } = await pair(request, xuan, ['chat'])
  xuan.model.enqueue({ chunks: ['进行中'], hold: true })
  const task = await api('POST', 'tasks', { prompt: '详细说明' })
  const path = `tasks/${task.id}`
  await api('POST', `${path}/run`, { steps: task.steps })
  await expect.poll(async () => (await api('GET', path)).answer).toContain('进行中')
  xuan.admin('POST', 'revoke', { id: device.id })
  await expect.poll(() => xuan.model.requests[0].cancelled).toBe(true)
  expect((await request.get(`${xuan.url}/api/session`)).status()).toBe(401)
})

import { expect, devices } from '@playwright/test'
import { existsSync } from 'node:fs'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { test, source, summary } from './fixtures/xuan.mjs'

async function requestPairing(page, xuan, name) {
  const { code } = xuan.admin('POST', 'invites', {})
  await page.getByTestId('pair-name').fill(name)
  await page.getByTestId('pair-code').fill(code)
  await page.getByTestId('pair-start').click()
  const phrase = page.getByTestId('pair-phrase')
  await expect(phrase).toBeVisible()
  const pending = xuan.admin('GET', 'pending').pending.find(p => p.name === name)
  expect(pending).toBeDefined()
  await expect(phrase).toContainText(pending.phrase)
  return pending.id
}

async function pair(page, xuan, name, permissions = ['chat']) {
  await page.goto(xuan.url)
  const id = await requestPairing(page, xuan, name)
  xuan.admin('POST', 'confirm', { id, allow: true, permissions })
  await expect(page.getByTestId('prompt')).toBeVisible()
  return xuan.admin('GET', 'devices').devices.find(d => d.name === name).id
}

async function send(page, prompt) {
  await page.getByTestId('prompt').fill(prompt)
  await page.getByTestId('create').click()
}

const status = (page, value) =>
  expect(page.getByTestId('task-state')).toHaveAttribute('data-status', value)

async function checkWidth(page) {
  const overflow = await page.evaluate(() =>
    document.documentElement.scrollWidth - window.innerWidth)
  expect(overflow).toBeLessThanOrEqual(1)
}

test('denied and invalidated pending pairings return to the pairing form', async ({ page, xuan }) => {
  await page.goto(xuan.url)
  const id = await requestPairing(page, xuan, '待确认')
  xuan.admin('POST', 'confirm', { id, allow: false, permissions: [] })
  await expect(page.getByRole('alert')).toContainText('已拒绝')
  await requestPairing(page, xuan, '重启前申请')
  await xuan.crashAndRestart()
  await expect(page.getByRole('alert')).toContainText('已过期')
  await expect(page.getByTestId('pair-code')).toBeVisible()
  expect((await page.request.get(`${xuan.url}/api/session`)).status()).toBe(401)
})

test('project folders persist, narrow retrieval and writes, and keep ordinary chat separate', async ({ page, xuan }) => {
  const dir = join(xuan.notes, '春季读书会')
  for (const folder of ['分享提纲', '活动安排', '阅读清单']) {
    await mkdir(join(dir, folder), { recursive: true })
  }
  await writeFile(join(dir, 'meeting.md'), '春季读书会在周日上午十点举行。')
  xuan.admin('POST', 'reindex', {})
  await pair(page, xuan, '桌面浏览器', ['chat', 'read', 'write'])
  await page.getByTestId('new-chat').click()
  await page.getByRole('button', { name: '新建项目' }).click()
  const dialog = page.getByRole('dialog')
  const create = dialog.getByRole('button', { name: '创建并使用' })
  await dialog.getByLabel('项目名称').fill('春季共读计划')
  await expect(create).toBeDisabled()
  await dialog.getByRole('button', { name: /读书笔记/ }).click()
  await dialog.getByRole('button', { name: '春季读书会' }).click()
  await dialog.getByRole('button', { name: '阅读清单' }).click()
  await expect(dialog).toContainText('没有子文件夹')
  await dialog.getByRole('button', { name: '春季读书会' }).click()
  await expect(dialog.getByRole('button', { name: '活动安排' })).toBeVisible()
  await expect(dialog).toContainText('读书笔记/春季读书会')
  await expect(create).toBeEnabled()
  if (process.env.XUAN_PROJECT_SCREENSHOT) {
    await page.screenshot({ path: process.env.XUAN_PROJECT_SCREENSHOT, animations: 'disabled' })
  }
  await create.click()
  await page.getByTestId('scope').click()
  await expect(page.getByTestId('permission-read')).toBeChecked()
  await expect(page.getByTestId('permission-read')).toBeDisabled()
  await expect(page.getByTestId('permission-write')).toBeChecked()
  await expect(page.getByTestId('root-notes')).toHaveCount(0)
  await dialog.getByRole('button', { name: '完成' }).click()
  const text = '周日 10:00'
  xuan.model.enqueue({ tool: { name: 'write', arguments: { root: 'notes', path: '时间.txt', content: text } } })
  xuan.model.enqueue({ chunks: ['已保存。'] })
  await send(page, '查找读书会时间，保存到时间.txt。')
  const context = page.getByTestId('project-context')
  await expect(context).toHaveText('项目：春季共读计划 · 读书笔记/春季读书会')
  await expect(context).toBeInViewport()
  await status(page, 'waiting')
  const prompt = xuan.model.requests[0].body.messages.at(-1).content
  expect(prompt).toContain('周日上午十点')
  expect(prompt).not.toContain(source)
  await expect(page.getByText('write notes/春季读书会/时间.txt')).toBeVisible()
  expect(existsSync(join(dir, '时间.txt'))).toBe(false)
  await page.getByTestId('approve').click()
  await status(page, 'completed')
  expect(await readFile(join(dir, '时间.txt'), 'utf8')).toBe(text)
  expect(existsSync(join(xuan.notes, '时间.txt'))).toBe(false)
  await xuan.crashAndRestart()
  await page.reload()
  await expect(context).toHaveText('项目：春季共读计划 · 读书笔记/春季读书会')
  xuan.model.enqueue({ chunks: ['暂无其他安排。'] })
  await send(page, '还有其他安排吗？')
  await status(page, 'completed')
  await expect(context).toHaveText('项目：春季共读计划 · 读书笔记/春季读书会')
  await page.getByTestId('new-chat').click()
  await page.getByRole('button', { name: '选择项目' }).click()
  await dialog.getByRole('button', { name: /春季共读计划/ }).click()
  await expect(page.getByRole('button', { name: /春季共读计划.*读书笔记/ })).toBeVisible()
  await page.getByRole('button', { name: '切回普通会话' }).click()
  xuan.model.enqueue({ chunks: ['你好！'] })
  await send(page, '聊聊天')
  await status(page, 'completed')
  await expect(context).toHaveCount(0)
  await expect(page.locator('.thread .tags')).toBeEmpty()
})

test('mobile project picker can cancel a Mac request without blocking ordinary chat', async ({ page, xuan }) => {
  await page.setViewportSize({ width: 375, height: 680 })
  xuan.admin('PUT', 'config', { ...xuan.config, roots: [] })
  await pair(page, xuan, '手机浏览器', ['chat', 'read'])
  await page.getByRole('button', { name: '新建项目' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('还没有授权的 Mac 文件夹')
  await dialog.getByRole('button', { name: '添加 Mac 文件夹' }).click()
  await expect(dialog).toContainText('等待 Mac 确认')
  await dialog.getByRole('button', { name: '取消请求' }).click()
  await expect(dialog.getByRole('alert')).toContainText('已取消')
  expect(xuan.admin('GET', 'folder-request').pending).toBeNull()
  await checkWidth(page)
  await page.getByRole('button', { name: '关闭', exact: true }).click()
  xuan.model.enqueue({ chunks: ['已为你列出计划。'] })
  await send(page, '制定计划')
  await status(page, 'completed')
})

test('first project folder needs explicit Mac consent, works immediately and can be revoked from a task', async ({ page, xuan }) => {
  const dir = join(xuan.notes, '共读资料')
  await mkdir(join(dir, '会议记录'), { recursive: true })
  await writeFile(join(dir, '提纲.md'), '每月选书讨论')
  xuan.admin('PUT', 'config', { ...xuan.config, roots: [] })
  await pair(page, xuan, '桌面浏览器', ['chat', 'read', 'write'])
  await page.getByRole('button', { name: '新建项目' }).click()
  const dialog = page.getByRole('dialog')
  const click = name => dialog.getByRole('button', { name, exact: true }).click()
  await dialog.getByLabel('项目名称').fill('春季共读计划')
  await expect(dialog).toContainText('停止运行中的任务')
  await click('添加 Mac 文件夹')
  await expect(dialog).toContainText('等待 Mac 确认')
  const ask = () => xuan.admin('GET', 'folder-request').pending
  expect(ask()).toMatchObject({ action: 'add', remote: false, device: '桌面浏览器' })
  expect(xuan.admin('GET', 'config').roots).toEqual([])
  xuan.admin('POST', 'folder-request', { id: ask().id, allow: false })
  await expect(dialog.getByRole('alert')).toContainText('已取消')
  await click('添加 Mac 文件夹')
  await expect(dialog).toContainText('等待 Mac 确认')
  xuan.admin('POST', 'folder-request', { id: ask().id, allow: true, path: dir })
  await expect(dialog.getByLabel('项目名称')).toHaveValue('春季共读计划')
  await expect(dialog.getByRole('button', { name: '会议记录' })).toBeVisible()
  await click('创建并使用')
  await expect(page.getByRole('button', { name: /春季共读计划.*共读资料/ })).toBeVisible()
  const [{ id }] = xuan.admin('GET', 'config').roots
  xuan.model.enqueue({ tool: { name: 'read', arguments: { root: id, path: '提纲.md' } } })
  xuan.model.enqueue({ chunks: ['每月选书讨论'] })
  await send(page, '阅读提纲，列出读书会主题')
  await status(page, 'completed')
  expect(xuan.model.requests[1].body.messages.at(-1).content).toBe('每月选书讨论')
  const activeChat = page.url()
  await page.getByTestId('prompt').fill('接下来讨论什么？')
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await click('编辑：本地模型')
  await dialog.getByLabel('显示名称').fill('项目助手')
  await click('保存模型')
  await expect(dialog.getByText('模型已保存')).toBeVisible()
  const updated = xuan.admin('GET', 'config')
  expect(updated.models[0].name).toBe('项目助手')
  expect(updated.roots).toMatchObject([{ id, path: dir, writable: false }])
  await click('项目目录')
  await expect(dialog).toHaveCount(1)
  await expect(dialog).toContainText('共读资料')
  await expect(dialog).toContainText('只读')
  if (process.env.XUAN_FOLDERS_SCREENSHOT) {
    await page.screenshot({ path: process.env.XUAN_FOLDERS_SCREENSHOT, animations: 'disabled' })
  }
  await click('允许申请写入')
  await expect(dialog).toContainText('等待 Mac 确认')
  expect(ask()).toMatchObject({ action: 'write', target: { id, writable: false } })
  xuan.admin('POST', 'folder-request', { id: ask().id, allow: true })
  await expect(dialog).toContainText('可申请写入')
  await click('撤销')
  await click('请求撤销')
  await expect(dialog).toContainText('等待 Mac 确认')
  expect(ask()).toMatchObject({ action: 'revoke', target: { id, writable: true } })
  xuan.admin('POST', 'folder-request', { id: ask().id, allow: true })
  await expect(dialog).toContainText('已撤销目录授权')
  await expect(dialog).toContainText('还没有授权的 Mac 文件夹')
  expect(xuan.admin('GET', 'config').roots).toEqual([])
  expect(xuan.admin('GET', 'config').models).toEqual(updated.models)
  expect((await (await page.request.get(`${xuan.url}/api/projects`)).json()).projects).toEqual([])
  await click('关闭')
  await expect(page).toHaveURL(activeChat)
  await expect(page.getByTestId('prompt')).toHaveValue('接下来讨论什么？')
})

test('desktop auto-plans, checks a citation and approves a local write', async ({ page, xuan }) => {
  await pair(page, xuan, '桌面浏览器', ['chat', 'read', 'write'])
  const output = join(xuan.notes, 'summary.md')
  xuan.model.enqueue({
    tool: { name: 'write', arguments: { root: 'notes', path: 'summary.md', content: summary } },
  })
  xuan.model.enqueue({ chunks: ['读书会安排已写入 summary.md。\n\n', summary] })
  await page.getByTestId('scope').click()
  for (const id of ['permission-read', 'permission-write', 'root-notes']) {
    await page.getByTestId(id).check()
  }
  await page.getByRole('dialog').getByRole('button', { name: '完成' }).click()
  await send(page, '查找读书会的时间和地点，把活动安排写入 summary.md。')
  await status(page, 'waiting')
  await expect(page.getByTestId('execution-plan')).toContainText('等待操作审批')
  const userMessage = xuan.model.requests[0].body.messages.at(-1).content
  expect(userMessage).toContain(source)
  await expect(page.locator('pre')).toContainText(summary)
  expect(existsSync(output)).toBe(false)
  await page.getByTestId('approve').click()
  await status(page, 'completed')
  expect(await readFile(output, 'utf8')).toBe(summary)
  await page.locator('summary').filter({ hasText: '引用来源' }).click()
  await expect(page.getByRole('heading', { name: /meeting\.md/ }).first()).toBeVisible()
  await expect(page.getByText(source, { exact: true })).toBeVisible()
  await expect(page.getByTestId('answer')).toContainText('读书会安排已写入')
  await expect(page.getByTestId('answer').getByText(summary)).toBeInViewport({ ratio: 1 })
  await checkWidth(page)
  if (process.env.XUAN_SCREENSHOT) {
    await page.screenshot({ path: process.env.XUAN_SCREENSHOT, animations: 'disabled' })
  }
  const audit = page.waitForResponse(r => r.url().endsWith('/audit'))
  await page.getByTestId('audit').click()
  const { events } = await (await audit).json()
  expect(events.map(e => e.type)).toEqual(expect.arrayContaining(['retrieval', 'approved', 'completed']))
  await expect(page.getByRole('dialog')).toContainText('已批准')
  expect(JSON.stringify(events)).not.toContain(summary)
})

test('mobile stops a live stream, reconnects, syncs desktop work and loses access on revocation',
  async ({ browser, page, xuan }) => {
    const mobile = await browser.newContext({ ...devices['Pixel 7'], locale: 'zh-CN' })
    try {
      const phone = await mobile.newPage()
      const id = await pair(phone, xuan, '手机浏览器')
      xuan.model.enqueue({ chunks: ['正在整理提纲'], hold: true })
      await send(phone, '整理本周计划')
      await expect(phone.getByText('正在整理提纲', { exact: false })).toBeVisible()
      await checkWidth(phone)
      await phone.getByTestId('stop').click()
      await status(phone, 'stopped')
      await expect.poll(() => xuan.model.requests[0].cancelled).toBe(true)

      // A daemon restart closes the existing SSE connection even if Chromium
      // keeps long-lived requests open when switching its network offline.
      await mobile.setOffline(true)
      await xuan.crashAndRestart()
      await pair(page, xuan, '桌面浏览器')
      const prompt = '列出出行清单'
      xuan.model.enqueue({ chunks: ['雨伞和水杯。'] })
      await send(page, prompt)
      await status(page, 'completed')
      await mobile.setOffline(false)
      await phone.getByRole('button', { name: '打开侧栏' }).click()
      await phone.getByRole('dialog').getByTitle(prompt).click()
      await expect(phone.getByText('雨伞和水杯。', { exact: false })).toBeVisible()
      await checkWidth(phone)
      xuan.admin('POST', 'revoke', { id })
      await expect(phone.getByTestId('pair-code')).toBeVisible()
      await phone.reload()
      await expect(phone.getByTestId('pair-code')).toBeVisible()
      await expect(phone.getByText(prompt)).toHaveCount(0)
      await status(page, 'completed')
    } finally {
      await mobile.close()
    }
  })

test('a conversation can be compressed, and its notes carried into a new one', async ({ page, xuan }) => {
  await mkdir(join(xuan.notes, '技术', 'git'), { recursive: true })
  await writeFile(join(xuan.notes, '技术', 'git', 'git常用命令.md'), '撤销最近一次提交')
  xuan.admin('POST', 'reindex', {})
  await pair(page, xuan, '桌面浏览器', ['chat', 'read'])
  await page.getByRole('button', { name: '知识库' }).click()
  await page.getByLabel('知识库关键词').fill('git')
  await page.getByRole('button', { name: '搜索', exact: true }).click()
  await expect(page.getByRole('dialog')).toContainText('git常用命令.md')
  await page.keyboard.press('Escape')

  xuan.model.enqueue({ chunks: ['建议选周日上午。'] })
  await send(page, '读书会定在哪天？')
  await status(page, 'completed')
  xuan.model.enqueue({ chunks: ['要点：读书会定在周日上午。'] })
  await page.getByTestId('compress').click()
  await expect(page.getByTestId('answer')).toContainText('要点：读书会定在周日上午。')
  await expect(page.getByTestId('context-meter')).toContainText('0/12 轮')
  xuan.model.enqueue({ chunks: ['好的，周日见。'] })
  await send(page, '那就这么定')
  await expect(page.getByTestId('answer')).toContainText('周日见')
  const followUp = JSON.stringify(xuan.model.requests[2].body.messages)
  expect(followUp).toContain('要点：读书会定在周日上午。')
  expect(followUp).not.toContain('建议选周日上午。')

  // Reach the turn limit, then move on to a new conversation.
  for (let i = 0; i < 9; i++) {
    xuan.model.enqueue({ chunks: [`第 ${i} 次回答`] })
    await send(page, `追问 ${i}`)
    await expect(page.getByTestId('answer')).toContainText(`第 ${i} 次回答`)
    await status(page, 'completed')
  }
  await expect(page.getByTestId('context-banner')).toBeVisible()
  await page.getByTestId('new-project-chat').click()
  await expect(page.getByTestId('carry-chip')).toBeVisible()
  await checkWidth(page)
  xuan.model.enqueue({ chunks: ['新要点：周日上午，已确认。'] })
  xuan.model.enqueue({ chunks: ['接着准备提纲。'] })
  await send(page, '继续准备')
  await expect(page.getByTestId('answer')).toContainText('接着准备提纲')
  await status(page, 'completed')
  await page.getByTestId('carried-notes').locator('summary').click()
  await expect(page.getByTestId('carried-notes')).toContainText('新要点：周日上午')
  expect(JSON.stringify(xuan.model.requests.at(-1).body.messages)).toContain('新要点：周日上午')
  await expect(page.locator('.turn')).toHaveCount(1)
})

test('the chosen theme applies immediately, survives a reload and keeps the layout intact', async ({ page, xuan }) => {
  await pair(page, xuan, '深色浏览器')
  const html = page.locator('html')
  await expect(html).toHaveAttribute('data-theme', 'light')
  await page.getByTestId('toggle-theme').click()
  await expect(html).toHaveAttribute('data-theme', 'dark')
  await expect(page.getByTestId('toggle-theme')).toHaveAttribute('aria-label', '切换到浅色模式')
  await checkWidth(page)
  await page.reload()
  await expect(page.getByTestId('toggle-theme')).toBeVisible()
  await expect(html).toHaveAttribute('data-theme', 'dark')
  await page.getByTestId('toggle-theme').click()
  await expect(html).toHaveAttribute('data-theme', 'light')
})

test('a turn can be regenerated and edited into a new turn', async ({ page, xuan }) => {
  await pair(page, xuan, '改写浏览器')
  xuan.model.enqueue({ chunks: ['第一版回答'] })
  await send(page, '介绍一下读书会')
  await status(page, 'completed')
  await expect(page.getByTestId('answer')).toContainText('第一版回答')

  // Regenerating a finished turn appends a new turn carrying the same question.
  xuan.model.enqueue({ chunks: ['第二版回答'] })
  await page.getByTestId('regenerate-turn-1').click()
  await expect(page.locator('.turn')).toHaveCount(2)
  await status(page, 'completed')
  await expect(page.getByTestId('answer')).toContainText('第二版回答')
  expect(JSON.stringify(xuan.model.requests[1].body.messages)).toContain('介绍一下读书会')

  // Editing a turn opens an inline composer prefilled with that turn's prompt.
  await page.getByTestId('edit-turn-1').click()
  const editor = page.getByTestId('turn-edit')
  await expect(editor).toBeVisible()
  await expect(editor.getByTestId('prompt')).toHaveValue('介绍一下读书会')
  await checkWidth(page)
  await editor.getByTestId('prompt').fill('介绍一下春季读书会')
  xuan.model.enqueue({ chunks: ['第三版回答'] })
  await editor.getByTestId('create').click()
  await expect(page.getByTestId('turn-edit')).toHaveCount(0)
  await expect(page.locator('.turn')).toHaveCount(3)
  await status(page, 'completed')
  await expect(page.getByTestId('answer')).toContainText('第三版回答')
  expect(JSON.stringify(xuan.model.requests[2].body.messages)).toContain('介绍一下春季读书会')
})

test('text attachments are added, dropped, removed and sent with the task', async ({ page, xuan }) => {
  await pair(page, xuan, '附件浏览器')
  const picker = page.getByTestId('attachment-input')
  const chip = page.getByTestId('attachment-chip')
  await picker.setInputFiles({ name: '笔记.md', mimeType: 'text/markdown', buffer: Buffer.from('读书会每周三晚七点') })
  await expect(chip).toHaveCount(1)
  await expect(chip).toContainText('笔记.md')

  // Dropping a file on the composer works without opening the file dialog.
  const dataTransfer = await page.evaluateHandle(() => {
    const dt = new DataTransfer()
    dt.items.add(new File(['三楼会议室已预定'], '会议.txt', { type: 'text/plain' }))
    return dt
  })
  await page.getByTestId('prompt').dispatchEvent('drop', { dataTransfer })
  await expect(chip).toHaveCount(2)
  await checkWidth(page)

  // Removing one attachment keeps the other, and only that one is sent.
  await page.getByLabel('移除附件 笔记.md').click()
  await expect(chip).toHaveCount(1)
  await expect(chip).toContainText('会议.txt')

  xuan.model.enqueue({ chunks: ['已读附件'] })
  await send(page, '总结附件')
  await status(page, 'completed')
  await expect(page.getByTestId('answer')).toContainText('已读附件')
  const body = JSON.stringify(xuan.model.requests[0].body.messages)
  expect(body).toContain('三楼会议室已预定')
  expect(body).not.toContain('读书会每周三晚七点')
  await expect(chip).toHaveCount(0)
})

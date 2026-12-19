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

async function plan(page, prompt) {
  await page.getByTestId('prompt').fill(prompt)
  await page.getByTestId('create').click()
  await status(page, 'planned')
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
  await expect(page.getByTestId('root-notes')).toHaveCount(0)
  await page.getByTestId('permission-write').check()
  await dialog.getByRole('button', { name: '完成' }).click()
  const text = '周日 10:00'
  xuan.model.enqueue({ tool: { name: 'write', arguments: { root: 'notes', path: '时间.txt', content: text } } })
  xuan.model.enqueue({ chunks: ['已保存。'] })
  await plan(page, '查找读书会时间，保存到时间.txt。')
  const context = page.getByTestId('project-context')
  await expect(context).toHaveText('项目：春季共读计划 · 读书笔记/春季读书会')
  await expect(context).toBeInViewport()
  await page.getByTestId('run').click()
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
  await plan(page, '还有其他安排吗？')
  await expect(context).toHaveText('项目：春季共读计划 · 读书笔记/春季读书会')
  await page.getByTestId('new-chat').click()
  await page.getByRole('button', { name: '选择项目' }).click()
  await dialog.getByRole('button', { name: /春季共读计划/ }).click()
  await expect(page.getByRole('button', { name: /春季共读计划.*读书笔记/ })).toBeVisible()
  await page.getByRole('button', { name: '切回普通会话' }).click()
  await plan(page, '聊聊天')
  await expect(context).toHaveCount(0)
  await expect(page.locator('.thread .tags')).toBeEmpty()
})

test('mobile gives Mac authorization instructions without blocking ordinary chat', async ({ page, xuan }) => {
  await page.setViewportSize({ width: 375, height: 680 })
  xuan.admin('PUT', 'config', { ...xuan.config, roots: [] })
  await pair(page, xuan, '手机浏览器', ['chat', 'read'])
  await page.getByRole('button', { name: '新建项目' }).click()
  await expect(page.getByRole('dialog')).toContainText('目录与工具')
  await expect(page.getByRole('dialog')).toContainText('应用更改')
  await checkWidth(page)
  await page.getByRole('button', { name: '关闭', exact: true }).click()
  await plan(page, '制定计划')
})

test('desktop edits a plan, checks a citation and approves a local write', async ({ page, xuan }) => {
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
  await plan(page, '查找读书会的时间和地点，把活动安排写入 summary.md。')
  const edited = '核对读书会通知中的日期、时间与地点'
  await page.getByTestId('step-0').fill(edited)
  expect(xuan.model.requests).toHaveLength(0)
  await page.getByTestId('run').click()
  await status(page, 'waiting')
  const userMessage = xuan.model.requests[0].body.messages.at(-1).content
  expect(userMessage).toContain(edited)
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
      await plan(phone, '整理本周计划')
      await phone.getByTestId('run').click()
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
      await plan(page, prompt)
      await page.getByTestId('run').click()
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

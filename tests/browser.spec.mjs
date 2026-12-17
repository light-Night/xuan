import { expect, devices } from '@playwright/test'
import { existsSync } from 'node:fs'
import { readFile } from 'node:fs/promises'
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

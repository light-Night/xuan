import { expect } from '@playwright/test'
import { test } from './fixtures/xuan.mjs'

async function connect(page, xuan, permissions = ['chat']) {
  const { code } = xuan.admin('POST', 'invites', {})
  const post = async (method, data) => (await page.request.post(`${xuan.url}/api/pair/${method}`, {
    headers: { Origin: xuan.url }, data,
  })).json()
  const { id } = await post('start', { code, name: 'Mac 浏览器' })
  xuan.admin('POST', 'confirm', { id, allow: true, permissions })
  expect(await post('poll', { id })).toEqual({ status: 'approved' })
  await page.goto(xuan.url)
  await expect(page.getByTestId('prompt')).toBeVisible()
}

test('web model edits keep the draft, update routing, and survive restart', async ({ page, xuan }) => {
  // Existing API profile: adding another model for it needs no new credentials.
  // No cloud calls or login Keychain operations, even when tested on macOS.
  const profile = { id: 'compatible', name: '通用对话', model: 'gpt-4.1', provider: 'openai', url: 'https://api.example.invalid/v1' }
  xuan.admin('PUT', 'config', { ...xuan.config, models: [...xuan.config.models, profile] })
  await connect(page, xuan)
  const button = name => page.getByRole('button', { name, exact: true })
  const prompt = page.getByTestId('prompt')
  const select = page.getByTestId('model')
  await prompt.fill('帮我整理读书会提纲')
  await button('设置').click()
  await button('添加本地模型').click()
  const tag = 'qwen3.5:9b-mlx'
  await button(tag).click()
  await expect(button('mock:cloud')).toHaveCount(0)
  await expect(page.getByLabel('模型名', { exact: true })).toHaveValue(tag)
  await page.getByLabel('显示名称').fill('本地推理')
  await button('保存模型').click()
  await button('编辑：本地推理').click()
  await page.getByLabel('显示名称').fill('通义千问')
  await button('保存模型').click()
  await button('设为默认：通义千问').click()
  await expect(page.getByText('已设为默认模型')).toBeVisible()
  await button('添加在线模型').click()
  await page.getByLabel('API 地址').fill(profile.url)
  await page.getByLabel('模型名', { exact: true }).fill('gpt-4.1-mini')
  await page.getByLabel('显示名称').fill('快速问答')
  await button('保存模型').click()
  await expect(button('编辑：快速问答')).toBeVisible()
  await expect(page.getByText('模型已保存')).toBeVisible()
  if (process.env.XUAN_MODELS_SCREENSHOT) {
    await page.screenshot({ path: process.env.XUAN_MODELS_SCREENSHOT, animations: 'disabled' })
  }
  await button('移除：快速问答').click()
  await button('确认移除').click()
  await expect(button('编辑：快速问答')).toHaveCount(0)
  await button('关闭').click()
  await expect(prompt).toHaveValue('帮我整理读书会提纲')
  const cfg = xuan.admin('GET', 'config')
  expect(cfg.models[0]).toMatchObject({ name: '通义千问', model: tag })
  expect(cfg.roots).toEqual(xuan.config.roots)
  expect(cfg.models).toHaveLength(3)
  await expect(select).toHaveValue(cfg.models[0].id)
  await expect(select).not.toContainText('通用对话')
  xuan.model.enqueue({ model: tag, chunks: ['已整理'] })
  await page.getByTestId('create').click()
  await page.getByTestId('run').click()
  await expect(page.getByTestId('answer')).toContainText('已整理')
  expect(xuan.model.requests[0].body.model).toBe(tag)
  await xuan.crashAndRestart()
  await page.reload()
  await page.getByTestId('new-chat').click()
  await expect(select).toHaveValue(cfg.models[0].id)
  await page.setViewportSize({ width: 375, height: 680 })
  await select.selectOption({ label: '管理模型与 API…' })
  await button('添加在线模型').click()
  await expect(page.getByRole('dialog').evaluate(el => el.scrollWidth <= el.clientWidth)).resolves.toBe(true)
  await button('取消').click()
  await button('关闭').click()
  await expect(select).toHaveValue(cfg.models[0].id)
})

test('online editor scopes a write-only key to the final destination and clears it on errors', async ({ page, xuan }) => {
  await connect(page, xuan, ['chat', 'cloud'])
  const button = name => page.getByRole('button', { name, exact: true })
  const secret = 'mock-value-only'
  const key = page.getByLabel('API 密钥')
  const url = page.getByLabel('API 地址')
  await button('设置').click()
  await button('添加在线模型').click()
  await expect(url).toHaveValue('https://api.openai.com/v1')
  await key.fill(secret)
  await button('Anthropic').click()
  await expect(key).toHaveValue('')
  await expect(url).toHaveValue('https://api.anthropic.com/v1')
  await button('Gemini').click()
  await expect(url).toHaveValue('https://generativelanguage.googleapis.com/v1beta')
  await key.fill(secret)
  const destination = 'https://api.example.invalid/custom'
  await url.fill(destination)
  await expect(key).toHaveValue('')
  await page.getByLabel('模型名', { exact: true }).fill('gemini-test')
  // Intercept only the credential write: never touch a developer's Keychain.
  let sent = false
  await page.route('**/api/settings/models', async route => {
    const request = route.request()
    expect(request.method()).toBe('POST')
    expect(request.headers()['x-csrf-token']).toBeTruthy()
    const body = request.postDataJSON()
    expect(body.fields).toMatchObject({ url: destination, provider: 'gemini', model: 'gemini-test' })
    sent = body.key === secret
    await route.fulfill({ status: 400, json: { error: 'model credential unavailable in macOS Keychain' } })
  })
  await key.fill(secret)
  await button('保存模型').click()
  await expect(page.getByRole('alert')).toContainText('钥匙串')
  expect(sent).toBe(true)
  await expect(key).toHaveValue('')
  expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]) + document.body.innerHTML)).not.toContain(secret)
  expect(xuan.model.requests).toHaveLength(0)
})

import { expect, test as base } from '@playwright/test'
import { execFileSync, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, mkdtemp, realpath, rm, writeFile } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { mockOllama } from './ollama.mjs'

const binary = process.env.XUAND
  ? resolve(process.env.XUAND)
  : fileURLToPath(new URL('../../bin/xuand', import.meta.url))

export const source = '秋季读书会定于周六下午三点在图书馆举行。请带上纸笔。'
export const summary = '周六 15:00，图书馆读书会；请带纸笔。'

// Each case gets its own database, browser profile, local admin socket and model.
// No app-specific test hooks and no reads of an existing user's Xuan data.
export const test = base.extend({
  xuan: async ({}, use) => {
    // A short path keeps the socket name below macOS's sockaddr_un limit.
    const tmp = await realpath(await mkdtemp('/tmp/xuan-e2e-'))
    const data = join(tmp, 'data')
    const notes = join(tmp, 'notes')
    const model = await mockOllama()
    const config = {
      models: [{ id: 'local', name: '本地模型', provider: 'ollama', model: 'xuan-test', url: model.url }],
      roots: [{ id: 'notes', name: '读书笔记', path: notes, writable: true }],
      commands: [], mcp: [], searchURL: '',
    }
    const admin = (method, path, body) => JSON.parse(execFileSync(
      binary, ['-data', data, 'admin', method, `/admin/${path}`],
      { input: JSON.stringify(body), timeout: 5000, stdio: 'pipe' },
    ))
    let proc, url
    async function start() {
      // Let the daemon bind an unused port; preserve the origin on restart.
      const addr = url ? new URL(url).host : '127.0.0.1:0'
      proc = spawn(binary, ['-data', data, '-listen', addr], { stdio: ['ignore', 'inherit', 'inherit'] })
      await once(proc, 'spawn')
      await expect(async () => {
        const status = admin('GET', 'status')
        expect(status.remote).toBe(false)
        expect(status.url).toMatch(/^http:\/\/127\.0\.0\.1:[1-9]\d*$/)
        if (url) expect(status.url).toBe(url)
        url = status.url
      }).toPass({ timeout: 8_000 })
    }
    async function stop(signal) {
      if (proc?.pid && proc.exitCode === null && proc.signalCode === null) {
        const done = once(proc, 'exit')
        proc.kill(signal)
        await done
      }
    }
    try {
      await mkdir(notes)
      await writeFile(join(notes, 'meeting.md'), '# 读书会\n\n' + source + '\n')
      await start()
      admin('PUT', 'config', config)
      admin('POST', 'reindex', {})
      await use({
        url, model, admin, notes, config,
        async crashAndRestart() {
          await stop('SIGKILL')
          await start()
        },
      })
    } finally {
      await stop('SIGTERM')
      model.close()
      await rm(tmp, { recursive: true, force: true })
    }
  },
})

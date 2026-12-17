import { defineConfig } from '@playwright/test'

export default defineConfig({
  testMatch: '**/*.spec.mjs',
  timeout: 45_000,
  expect: { timeout: 10_000 },
  reporter: 'list',
  workers: 1,
  use: {
    browserName: 'chromium',
    channel: process.env.XUAN_BROWSER_CHANNEL || undefined,
    locale: 'zh-CN',
    timezoneId: 'Asia/Shanghai',
    viewport: { width: 1440, height: 1080 },
    serviceWorkers: 'block',
  },
})

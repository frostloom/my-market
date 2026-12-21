import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './live',
  testMatch: /frontend-gaps\.spec\.ts/,
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 15_000 },
  reporter: [['list']],
  use: {
    channel: 'chrome',
    headless: true,
    trace: 'retain-on-failure',
  },
})

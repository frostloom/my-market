import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './tests',
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [['list']],
  use: {
    baseURL: 'http://localhost:5273',
    channel: 'chrome',
    headless: true,
    trace: 'retain-on-failure',
  },
  webServer: [
    {
      command: 'pnpm --dir ../customer-web exec vite --port 5273 --strictPort --host 127.0.0.1',
      url: 'http://127.0.0.1:5273/',
      reuseExistingServer: false,
      timeout: 120_000,
    },
    {
      command: 'pnpm --dir ../operations-web exec vite --port 5274 --strictPort --host 127.0.0.1',
      url: 'http://127.0.0.1:5274/',
      reuseExistingServer: false,
      timeout: 120_000,
    },
  ],
})

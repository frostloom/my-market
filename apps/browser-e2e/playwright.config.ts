import { defineConfig } from '@playwright/test'

/**
 * Browser E2E for the two web apps.
 *
 * The pages are served by Vite dev servers; the API origin is passed in as
 * `VITE_API_BASE_URL`, exactly as the app reads it in production. A test that
 * hardcoded the API origin would pass while the shipped page talked to the
 * wrong host.
 *
 * The browser is the system Chrome (`channel: 'chrome'`) rather than a
 * downloaded Chromium: the machine has Chrome, and pinning the browser binary
 * to a download would make the suite unrunnable offline for no gain in what it
 * proves about the page.
 */
export default defineConfig({
  testDir: './tests',
  // Mint the buyer's bearer once per run (five-minute tokens outlive no suite).
  globalSetup: './global-setup.ts',
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [['list']],
  use: {
    // Both apps are served by their own Vite dev server; the customer page is
    // the default because every test in the customer suite navigates by path.
    baseURL: 'http://localhost:5273',
    channel: 'chrome',
    headless: true,
    trace: 'retain-on-failure',
  },
  webServer: [
    {
      // The customer page, with its API origin pointed at the running stack.
      command: 'pnpm --dir ../customer-web exec vite --port 5273 --strictPort',
      url: 'http://localhost:5273/browser-harness.html',
      reuseExistingServer: !process.env.CI,
      timeout: 120_000,
      env: { VITE_API_BASE_URL: process.env.CUSTOMER_API_BASE_URL ?? '' },
    },
    {
      command: 'pnpm --dir ../operations-web exec vite --port 5274 --strictPort',
      url: 'http://localhost:5274/',
      reuseExistingServer: !process.env.CI,
      timeout: 120_000,
      env: { VITE_API_BASE_URL: process.env.OPERATIONS_API_BASE_URL ?? '' },
    },
  ],
})

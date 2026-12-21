import { defineConfig } from '@playwright/test'

const edge = process.env.E2E_LIVE_EDGE_URL || 'http://127.0.0.1:28091'
const trade = process.env.E2E_LIVE_TRADE_URL || 'http://127.0.0.1:28092'
const gateway = process.env.E2E_LIVE_GATEWAY_URL || 'http://127.0.0.1:18080'
const oidcIssuer = process.env.E2E_LIVE_OIDC_ISSUER || 'http://127.0.0.1:8080/realms/my-market'
const oidcClientId = process.env.E2E_LIVE_OIDC_CLIENT_ID || 'commerce-edge'
const webEnv = {
  VITE_EDGE_URL: edge,
  VITE_TRADE_URL: trade,
  VITE_GATEWAY_URL: gateway,
  VITE_OIDC_ISSUER: oidcIssuer,
  VITE_OIDC_CLIENT_ID: oidcClientId,
}

export default defineConfig({
  testDir: './live',
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 15_000 },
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
      env: webEnv,
    },
    {
      command: 'pnpm --dir ../operations-web exec vite --port 5274 --strictPort --host 127.0.0.1',
      url: 'http://127.0.0.1:5274/',
      reuseExistingServer: false,
      timeout: 120_000,
      env: webEnv,
    },
  ],
})

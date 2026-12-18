import type { Page } from '@playwright/test'

export async function signInWithToken(page: Page, token: string, subject = 'live-buyer') {
  await page.addInitScript((session) => {
    localStorage.setItem('my-market.oidc.session', JSON.stringify(session))
    localStorage.setItem('my-market:telemetry-consent', 'false')
  }, {
    accessToken: token,
    expiresAt: Date.now() + 24 * 60 * 60 * 1000,
    subject,
    roles: ['customer', 'merchant-owner'],
  })
}

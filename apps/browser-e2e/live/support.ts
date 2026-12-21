import type { Page } from '@playwright/test'

export async function signInWithKeycloak(page: Page, username: string, password: string) {
  await page.goto('/signin?redirect=/account')
  await page.getByRole('button', { name: '使用 Keycloak 登录' }).click()
  await page.waitForURL(/\/realms\/.+\/protocol\/openid-connect\/auth/)
  await page.locator('#username').fill(username)
  await page.locator('#password').fill(password)
  await page.locator('#kc-login').click()
}

export async function signInWithToken(
  page: Page,
  token: string,
  subject = 'live-buyer',
  roles: string[] = ['customer', 'merchant-owner'],
) {
  await page.addInitScript((session) => {
    localStorage.setItem('my-market.oidc.session', JSON.stringify(session))
    localStorage.setItem('my-market:telemetry-consent', 'false')
  }, {
    accessToken: token,
    expiresAt: Date.now() + 24 * 60 * 60 * 1000,
    subject,
    roles,
  })
}

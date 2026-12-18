import { expect, type Page, type Route } from '@playwright/test'

export type ApiHandler = (route: Route, body: unknown, url: URL) => Promise<void> | void

function fakeJwt(subject: string, roles: string[]): string {
  const header = Buffer.from(JSON.stringify({ alg: 'none', typ: 'JWT' })).toString('base64url')
  const payload = Buffer.from(JSON.stringify({ sub: subject, realm_access: { roles } })).toString('base64url')
  return `${header}.${payload}.test`
}

export async function signIn(page: Page, roles = ['customer'], subject = 'browser-buyer') {
  const session = {
    accessToken: fakeJwt(subject, roles),
    expiresAt: Date.now() + 24 * 60 * 60 * 1000,
    subject,
    roles,
  }
  await page.addInitScript((value) => {
    localStorage.setItem('my-market.oidc.session', JSON.stringify(value))
    localStorage.setItem('my-market:telemetry-consent', 'false')
  }, session)
}

export function trackPageErrors(page: Page): string[] {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(error.message))
  return errors
}

export function json(route: Route, body: unknown, status = 200) {
  return route.fulfill({
    status,
    contentType: 'application/json',
    body: status === 204 ? '' : JSON.stringify(body),
  })
}

/**
 * Intercepts every API call in the browser. Tests declare the exact method and
 * pathname they need; an undeclared call fails loudly with 404 and a visible
 * error instead of silently reaching a dev proxy.
 */
export async function mockApi(page: Page, handlers: Record<string, ApiHandler>) {
  await page.route('**/api/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const key = `${request.method()} ${url.pathname}`
    const handler = handlers[key]
    if (!handler) {
      await route.fulfill({
        status: 404,
        contentType: 'application/json',
        body: JSON.stringify({ error: `unmocked browser e2e API call: ${key}` }),
      })
      return
    }
    let body: unknown
    try {
      body = request.postDataJSON()
    } catch {
      body = undefined
    }
    await handler(route, body, url)
  })
}

export async function expectNoErrors(page: Page, errors: string[]) {
  await expect(page.locator('[role="alert"]')).toHaveCount(0)
  expect(errors).toEqual([])
}

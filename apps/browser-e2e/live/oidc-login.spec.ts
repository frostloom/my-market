import { expect, test } from '@playwright/test'
import { signInWithKeycloak } from './support'

const username = process.env.E2E_LIVE_OIDC_USERNAME ?? ''
const password = process.env.E2E_LIVE_OIDC_PASSWORD ?? ''
const issuer = process.env.E2E_LIVE_OIDC_ISSUER || 'http://127.0.0.1:8080/realms/my-market'

test.describe('customer web OIDC authorization code + PKCE', () => {
  test.skip(!username || !password, 'E2E_LIVE_OIDC_USERNAME and E2E_LIVE_OIDC_PASSWORD are required')

  test('logs in through Keycloak, calls authenticated APIs and manages an address', async ({ page }) => {
    const detail = `OIDC 登录验收 ${Date.now()}`
    await signInWithKeycloak(page, username, password)

    await expect(page).toHaveURL(/\/account$/)
    await expect(page.getByRole('heading', { name: '我的资料、地址与收藏' })).toBeVisible()
    await expect(page.getByText('角色：customer')).toBeVisible()

    const session = await page.evaluate(() => JSON.parse(localStorage.getItem('my-market.oidc.session') || 'null'))
    expect(session?.accessToken, 'PKCE callback stores an access token').toBeTruthy()
    expect(session?.subject, 'PKCE callback stores the subject').toBeTruthy()
    const claims = JSON.parse(Buffer.from(String(session.accessToken).split('.')[1], 'base64url').toString())
    expect(claims.iss).toBe(issuer)
    expect(claims.aud).toContain('my-market-api')

    await page.getByLabel('收件人').fill('OIDC 买家')
    await page.getByLabel('电话').fill('13800000000')
    await page.getByLabel('省').fill('浙江省')
    await page.getByLabel('市').fill('杭州市')
    await page.getByLabel('区').fill('西湖区')
    await page.getByLabel('详细地址').fill(detail)
    await page.getByRole('button', { name: '添加地址' }).click()
    await expect(page.getByText('地址已添加')).toBeVisible()
    const row = page.locator('tr', { hasText: detail })
    await expect(row).toBeVisible()

    await row.getByRole('button', { name: '删除' }).click()
    await expect(page.getByText(detail)).toHaveCount(0)
  })
})

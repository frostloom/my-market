import { expect, test } from '@playwright/test'
import { expectNoErrors, json, mockApi, signIn, trackPageErrors } from './support'

const OPS = 'http://localhost:5274'

test.describe('self-registration entry', () => {
  test('customer signup offers buyer or merchant and keeps operations closed', async ({ page }) => {
    const errors = trackPageErrors(page)
    await page.route('**/protocol/openid-connect/registrations**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'text/html; charset=utf-8',
        body: '<h1>Keycloak 注册</h1>',
      }))

    await page.goto('/signin')
    await expect(page.getByRole('heading', { name: '进入 好物商城' })).toBeVisible()
    await expect(page.getByText('平台运营账号仅限授权人员，由管理员开通，不开放自助注册。')).toBeVisible()
    await page.getByRole('link', { name: '注册新账号' }).click()
    await expect(page).toHaveURL(/\/signup$/)
    await expect(page.getByRole('heading', { name: '注册买家账号' })).toBeVisible()
    const buyerTab = page.getByRole('tab', { name: '买家' })
    const merchantTab = page.getByRole('tab', { name: '商家' })
    await expect(buyerTab).toHaveAttribute('aria-selected', 'true')
    await expect(merchantTab).toHaveAttribute('aria-selected', 'false')
    await expect(page.getByRole('button', { name: '立即注册买家账号' })).toBeVisible()
    await expect(page.getByText(/运营/)).toHaveCount(0)
    await expect(page.getByText(/Keycloak|PKCE|仅限|自助注册/)).toHaveCount(0)

    await merchantTab.click()
    await expect(merchantTab).toHaveAttribute('aria-selected', 'true')
    await expect(buyerTab).toHaveAttribute('aria-selected', 'false')
    await expect(page.getByRole('heading', { name: '注册商家账号' })).toBeVisible()
    await expect(page.getByRole('button', { name: '立即注册商家账号' })).toBeVisible()
    await buyerTab.click()
    await expect(buyerTab).toHaveAttribute('aria-selected', 'true')
    await expect(page.getByRole('heading', { name: '注册买家账号' })).toBeVisible()
    await page.getByRole('button', { name: '立即注册买家账号' }).click()
    await expect(page.getByRole('heading', { name: 'Keycloak 注册' })).toBeVisible()
    const registration = new URL(page.url())
    expect(registration.origin + registration.pathname).toBe(
      'http://127.0.0.1:8080/realms/my-market/protocol/openid-connect/registrations',
    )
    expect(registration.searchParams.get('client_id')).toBe('commerce-edge')
    expect(registration.searchParams.get('redirect_uri')).toBe('http://localhost:5273/auth/callback?app=buyer')
    expect(registration.searchParams.get('code_challenge_method')).toBe('S256')
    expect(registration.searchParams.get('state')).toBeTruthy()
    await expectNoErrors(page, errors)
  })

  test('operations signup offers merchant registration and links buyers to the storefront', async ({ page }) => {
    const errors = trackPageErrors(page)
    await page.route('**/protocol/openid-connect/registrations**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'text/html; charset=utf-8',
        body: '<h1>Keycloak 注册</h1>',
      }))

    await page.goto(`${OPS}/signin`)
    await expect(page.getByRole('heading', { name: '进入工作台' })).toBeVisible()
    await page.getByRole('link', { name: '注册新账号' }).click()
    await expect(page).toHaveURL(`${OPS}/signup`)
    await expect(page.getByRole('heading', { name: '注册商家账号' })).toBeVisible()
    const merchantTab = page.getByRole('tab', { name: '商家' })
    const buyerTab = page.getByRole('tab', { name: '买家' })
    await expect(merchantTab).toHaveAttribute('aria-selected', 'true')
    await expect(buyerTab).toHaveAttribute('aria-selected', 'false')
    await expect(page.getByRole('button', { name: '立即注册商家账号' })).toBeVisible()
    await expect(page.getByText(/运营/)).toHaveCount(0)
    await expect(page.getByText(/Keycloak|PKCE|仅限|自助注册/)).toHaveCount(0)

    await buyerTab.click()
    await expect(buyerTab).toHaveAttribute('aria-selected', 'true')
    await expect(merchantTab).toHaveAttribute('aria-selected', 'false')
    await expect(page.getByRole('heading', { name: '注册买家账号' })).toBeVisible()
    await expect(page.getByRole('button', { name: '立即注册买家账号' })).toBeVisible()
    await merchantTab.click()
    await expect(merchantTab).toHaveAttribute('aria-selected', 'true')
    await page.getByRole('button', { name: '立即注册商家账号' }).click()
    await expect(page.getByRole('heading', { name: 'Keycloak 注册' })).toBeVisible()
    const registration = new URL(page.url())
    expect(registration.pathname).toBe('/realms/my-market/protocol/openid-connect/registrations')
    expect(registration.searchParams.get('redirect_uri')).toBe('http://localhost:5274/auth/callback?app=merchant')
    expect(registration.searchParams.get('client_id')).toBe('commerce-edge')
    expect(registration.searchParams.get('code_challenge_method')).toBe('S256')
    await expectNoErrors(page, errors)
  })

  test('role choices stay switchable and submit starts registration without another click', async ({ page }) => {
    await page.route('**/protocol/openid-connect/registrations**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'text/html; charset=utf-8',
        body: '<h1>Keycloak 注册</h1>',
      }))

    await page.goto('/signup')
    await page.getByRole('tab', { name: '商家' }).click()
    await expect(page).toHaveURL(/\/signup$/)
    await expect(page.getByRole('tab', { name: '商家' })).toHaveAttribute('aria-selected', 'true')
    await page.getByRole('tab', { name: '买家' }).click()
    await expect(page.getByRole('tab', { name: '买家' })).toHaveAttribute('aria-selected', 'true')
    await page.getByRole('tab', { name: '商家' }).click()
    await page.getByRole('button', { name: '立即注册商家账号' }).click()
    await expect(page.getByRole('heading', { name: 'Keycloak 注册' })).toBeVisible()
    const merchantRegistration = new URL(page.url())
    expect(merchantRegistration.pathname).toBe('/realms/my-market/protocol/openid-connect/registrations')
    expect(merchantRegistration.searchParams.get('redirect_uri')).toBe('http://127.0.0.1:5274/auth/callback?app=merchant')

    await page.goto(`${OPS}/signup`)
    await page.getByRole('tab', { name: '买家' }).click()
    await expect(page).toHaveURL(/\/signup$/)
    await expect(page.getByRole('tab', { name: '买家' })).toHaveAttribute('aria-selected', 'true')
    await page.getByRole('button', { name: '立即注册买家账号' }).click()
    await expect(page.getByRole('heading', { name: 'Keycloak 注册' })).toBeVisible()
    const buyerRegistration = new URL(page.url())
    expect(buyerRegistration.pathname).toBe('/realms/my-market/protocol/openid-connect/registrations')
    expect(buyerRegistration.searchParams.get('redirect_uri')).toBe('http://127.0.0.1:5273/auth/callback?app=buyer')
  })

  test('signup page sends existing accounts straight to sign in', async ({ page }) => {
    await page.route('**/protocol/openid-connect/auth**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'text/html; charset=utf-8',
        body: '<h1>Keycloak 登录</h1>',
      }))

    await page.goto('/signup')
    await page.locator('.signup-topbar').getByRole('button', { name: '登录' }).click()
    await expect(page.getByRole('heading', { name: 'Keycloak 登录' })).toBeVisible()
    const authorization = new URL(page.url())
    expect(authorization.pathname).toBe('/realms/my-market/protocol/openid-connect/auth')
    expect(authorization.searchParams.get('redirect_uri')).toBe('http://localhost:5273/auth/callback?app=buyer')
  })

  test('customer identity can enter merchant onboarding and is refused operator routes', async ({ page }) => {
    await signIn(page, ['customer'], 'new-merchant')
    const errors = trackPageErrors(page)
    await mockApi(page, {
      'GET /api/merchants/applications/mine': (route) => json(route, undefined, 204),
      'GET /api/me/shops': (route) => json(route, []),
    })

    await page.goto(`${OPS}/merchant/onboarding`)
    await expect(page.getByRole('heading', { name: '入驻申请', exact: true })).toBeVisible()
    await expect(page.getByRole('heading', { name: '提交入驻申请' })).toBeVisible()
    await expect(page.getByRole('link', { name: '入驻申请' })).toBeVisible()
    await expect(page.getByRole('link', { name: '商品与品类' })).toHaveCount(0)

    await page.goto(`${OPS}/ops/products`)
    await expect(page).toHaveURL(/\/forbidden\?redirect=/)
    await expect(page.getByRole('heading', { name: '无权访问' })).toBeVisible()
    await expectNoErrors(page, errors)
  })
})

import { expect, test, type APIRequestContext } from '@playwright/test'
import { signInWithToken } from './support'

const buyerToken = process.env.E2E_LIVE_BUYER_TOKEN ?? ''
const operatorToken = process.env.E2E_LIVE_OPERATOR_TOKEN ?? ''
const edge = process.env.E2E_LIVE_EDGE_URL || 'http://127.0.0.1:28091'
const trade = process.env.E2E_LIVE_TRADE_URL || 'http://127.0.0.1:28092'

type Shop = { shopId: number; name: string; role: string }

async function ensureMerchantShop(
  request: APIRequestContext,
  run: string,
): Promise<Shop> {
  const shopsResponse = await request.get(`${edge}/api/me/shops`, {
    headers: { Authorization: `Bearer ${buyerToken}` },
  })
  expect(shopsResponse.ok()).toBeTruthy()
  const shops = (await shopsResponse.json()) as Shop[]
  if (shops.length > 0) return shops[0]

  let applicationId = 0
  let version = 0
  const mineResponse = await request.get(`${edge}/api/merchants/applications/mine`, {
    headers: { Authorization: `Bearer ${buyerToken}` },
  })
  if (mineResponse.status() === 200) {
    const mine = (await mineResponse.json()) as { applicationId: number; status: string; version: number }
    if (mine.status === 'PENDING') {
      applicationId = mine.applicationId
      version = mine.version
    }
  }
  if (!applicationId) {
    const applyResponse = await request.post(`${edge}/api/merchants/applications`, {
      headers: { Authorization: `Bearer ${buyerToken}` },
      data: { shopName: `浏览器验收店铺-${run}`, contactPhone: '13800138000' },
    })
    expect(applyResponse.status()).toBe(201)
    applicationId = (await applyResponse.json()) as number
    const pendingResponse = await request.get(`${edge}/api/merchants/applications/mine`, {
      headers: { Authorization: `Bearer ${buyerToken}` },
    })
    const mine = (await pendingResponse.json()) as { version: number }
    version = mine.version
  }
  const approveResponse = await request.post(
    `${edge}/api/merchants/applications/${applicationId}/approve`,
    {
      headers: { Authorization: `Bearer ${operatorToken}` },
      data: { expectedVersion: version },
    },
  )
  expect(approveResponse.ok()).toBeTruthy()
  const approved = (await approveResponse.json()) as { shopId: number }
  const afterResponse = await request.get(`${edge}/api/me/shops`, {
    headers: { Authorization: `Bearer ${buyerToken}` },
  })
  const afterShops = (await afterResponse.json()) as Shop[]
  const shop = afterShops.find((item) => item.shopId === approved.shopId)
  expect(shop, 'approved shop appears in the merchant shop list').toBeTruthy()
  return shop!
}

test.describe('operations web operator flows against the live stack', () => {
  test.skip(!buyerToken || !operatorToken,
    'E2E_LIVE_BUYER_TOKEN and E2E_LIVE_OPERATOR_TOKEN are required for live operator browser flows')

  test('approves a pending merchant application from the operator queue', async ({ page, request }) => {
    const run = Date.now().toString()
    const shopName = `浏览器审批店铺-${run}`
    const subject = `browser-approval-${run}`
    const applicationResponse = await request.post(`${edge}/api/merchants/applications/on-behalf`, {
      headers: { Authorization: `Bearer ${operatorToken}` },
      data: { subjectId: subject, shopName, contactPhone: '13800138009' },
    })
    expect(applicationResponse.status()).toBe(201)
    const applicationId = (await applicationResponse.json()) as number

    await signInWithToken(page, operatorToken, 'live-human-operator', ['platform-operator'])
    await page.goto('http://localhost:5274/ops/applications')
    await expect(page.getByRole('heading', { name: '商家审核' })).toBeVisible()
    const row = page.locator('tr', { hasText: shopName })
    await expect(row).toBeVisible()
    await row.getByRole('button', { name: '通过' }).click()
    await expect(page.getByText(`已通过申请 #${applicationId}`)).toBeVisible()
    await expect(row).toHaveCount(0)
  })

  test('reviews a submitted product from the operator queue', async ({ page, request }) => {
    const run = Date.now().toString()
    const shop = await ensureMerchantShop(request, run)
    const productName = `浏览器审核商品-${run}`
    const createResponse = await request.post(`${edge}/api/products`, {
      headers: { Authorization: `Bearer ${buyerToken}` },
      data: {
        shopId: shop.shopId,
        name: productName,
        spec: 'live browser review',
        priceCents: 1590,
        aiProduct: false,
        entitlementKind: 'NONE',
      },
    })
    expect(createResponse.status()).toBe(201)
    const product = (await createResponse.json()) as { productId: number; version: number }
    const submitResponse = await request.post(`${edge}/api/products/${product.productId}/submit`, {
      headers: { Authorization: `Bearer ${buyerToken}` },
      data: { expectedVersion: product.version },
    })
    expect(submitResponse.ok()).toBeTruthy()
    const submitted = (await submitResponse.json()) as { version: number }

    await signInWithToken(page, operatorToken, 'live-human-operator', ['platform-operator'])
    await page.goto('http://localhost:5274/ops/products')
    await expect(page.getByRole('heading', { name: '商品审核' })).toBeVisible()
    const row = page.locator('tr', { hasText: productName })
    await expect(row).toBeVisible()
    await row.getByRole('button', { name: '选择审核' }).click()
    await expect(page.getByLabel('商品 ID')).toHaveValue(String(product.productId))
    await expect(page.getByLabel('期望版本')).toHaveValue(String(submitted.version))
    await page.getByRole('button', { name: '提交审核' }).click()
    await expect(
      page.getByText(`商品 #${product.productId} ${productName} → PUBLISHED（版本 ${submitted.version + 1}）`),
    ).toBeVisible()
  })

  test('loads the analytics catalogue and runs a metric query', async ({ page }) => {
    await signInWithToken(page, operatorToken, 'live-human-operator', ['platform-operator'])
    await page.goto('http://localhost:5274/ops/analytics')
    await expect(page.getByRole('heading', { name: '经营分析' })).toBeVisible()
    await expect(page.getByText(/样本量口径：/)).toBeVisible()
    await expect(page.getByText(/数据暂定|数据稳定/).first()).toBeVisible()
    await page.getByRole('button', { name: /^查询$/ }).click()
    await expect(page.getByText('数据质量 / 样本量')).toBeVisible()
    await expect(page.getByText('时间窗口')).toBeVisible()
  })
})

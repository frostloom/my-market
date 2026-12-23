import { expect, request as playwrightRequest, test, type APIRequestContext } from '@playwright/test'
import { signInWithToken } from './support'

const buyerToken = process.env.E2E_LIVE_BUYER_TOKEN ?? ''
const operatorToken = process.env.E2E_LIVE_OPERATOR_TOKEN ?? ''
const edge = process.env.E2E_LIVE_EDGE_URL || 'http://127.0.0.1:28091'
const trade = process.env.E2E_LIVE_TRADE_URL || 'http://127.0.0.1:28092'
const customerWeb = (process.env.E2E_LIVE_CUSTOMER_WEB_URL || 'http://localhost:5273').replace(/\/$/, '')
const operationsWeb = (process.env.E2E_LIVE_OPERATIONS_WEB_URL || 'http://localhost:5274').replace(/\/$/, '')

type Shop = { shopId: number; name: string; role: string }
type Product = { productId: number; version: number; status: string; category: string }

const run = Date.now().toString(36).slice(-5)
const homeCategory = `家居-${run}`
const digitalCategory = `数码-${run}`
const opsDraftCategory = `代建-${run}`
const merchantCategory = `户外-${run}`
const merchantEditedCategory = `宠物-${run}`
const homeProductName = `蘑菇桌灯-${run}`
const digitalProductName = `降噪耳机-${run}`
const draftProductName = `草稿边几-${run}`

let state: {
  shopId: number
  publishedHomeId: number
  publishedDigitalId: number
  draftHomeId: number
}
let api: APIRequestContext

function escaped(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

async function ensureMerchantShop(context: APIRequestContext, requestRun: string): Promise<Shop> {
  const headers = { Authorization: `Bearer ${buyerToken}` }
  const shopsResponse = await context.get(`${edge}/api/me/shops`, { headers })
  expect(shopsResponse.ok()).toBeTruthy()
  const shops = (await shopsResponse.json()) as Shop[]
  if (shops.length > 0) return shops[0]

  let applicationId = 0
  let version = 0
  const mineResponse = await context.get(`${edge}/api/merchants/applications/mine`, { headers })
  if (mineResponse.status() === 200) {
    const mine = (await mineResponse.json()) as { applicationId: number; status: string; version: number }
    if (mine.status === 'PENDING') {
      applicationId = mine.applicationId
      version = mine.version
    }
  }
  if (!applicationId) {
    const applyResponse = await context.post(`${edge}/api/merchants/applications`, {
      headers,
      data: { shopName: `品类验收店铺-${requestRun}`, contactPhone: '13800138000' },
    })
    expect(applyResponse.status()).toBe(201)
    applicationId = (await applyResponse.json()) as number
    const pendingResponse = await context.get(`${edge}/api/merchants/applications/mine`, { headers })
    const pending = (await pendingResponse.json()) as { version: number }
    version = pending.version
  }
  const approveResponse = await context.post(`${edge}/api/merchants/applications/${applicationId}/approve`, {
    headers: { Authorization: `Bearer ${operatorToken}` },
    data: { expectedVersion: version },
  })
  expect(approveResponse.ok()).toBeTruthy()
  const approved = (await approveResponse.json()) as { shopId: number }
  const afterResponse = await context.get(`${edge}/api/me/shops`, { headers })
  const afterShops = (await afterResponse.json()) as Shop[]
  const shop = afterShops.find((item) => item.shopId === approved.shopId)
  expect(shop, 'approved shop appears in the merchant shop list').toBeTruthy()
  return shop!
}

async function createProduct(
  context: APIRequestContext,
  shopId: number,
  name: string,
  spec: string,
  category: string,
  priceCents: number,
): Promise<Product> {
  const response = await context.post(`${edge}/api/products`, {
    headers: { Authorization: `Bearer ${buyerToken}` },
    data: {
      shopId,
      name,
      spec,
      category,
      priceCents,
      aiProduct: false,
      entitlementKind: 'NONE',
    },
  })
  expect(response.status()).toBe(201)
  return (await response.json()) as Product
}

async function publishProduct(context: APIRequestContext, product: Product, index: number): Promise<number> {
  const submittedResponse = await context.post(`${edge}/api/products/${product.productId}/submit`, {
    headers: { Authorization: `Bearer ${buyerToken}` },
    data: { expectedVersion: product.version },
  })
  expect(submittedResponse.ok()).toBeTruthy()
  const submitted = (await submittedResponse.json()) as { version: number }

  const reviewResponse = await context.post(`${edge}/api/products/${product.productId}/review`, {
    headers: { Authorization: `Bearer ${operatorToken}` },
    data: { decision: 'APPROVE', expectedVersion: submitted.version },
  })
  expect(reviewResponse.ok()).toBeTruthy()

  const stockResponse = await context.post(
    `${trade}/api/shops/${state.shopId}/inventory/${product.productId}/stock-in`,
    {
      headers: { Authorization: `Bearer ${buyerToken}` },
      data: {
        quantity: 5,
        reason: '品类页面浏览器验收',
        idemKey: `category-browser-${run}-${index}`,
      },
    },
  )
  expect(stockResponse.ok()).toBeTruthy()
  return product.productId
}

test.beforeAll(async () => {
  if (!buyerToken || !operatorToken) return
  api = await playwrightRequest.newContext()
  state = { shopId: 0, publishedHomeId: 0, publishedDigitalId: 0, draftHomeId: 0 }
  state.shopId = (await ensureMerchantShop(api, run)).shopId

  const home = await createProduct(api, state.shopId, homeProductName, '燕麦白', homeCategory, 19900)
  state.publishedHomeId = await publishProduct(api, home, 1)
  const digital = await createProduct(api, state.shopId, digitalProductName, '墨黑', digitalCategory, 39900)
  state.publishedDigitalId = await publishProduct(api, digital, 2)
  const draft = await createProduct(api, state.shopId, draftProductName, '原木色', homeCategory, 25900)
  state.draftHomeId = draft.productId
})

test.afterAll(async () => {
  await api?.dispose()
})

test.describe('category pages against the live commerce stack', () => {
  test.skip(!buyerToken || !operatorToken,
    'E2E_LIVE_BUYER_TOKEN and E2E_LIVE_OPERATOR_TOKEN are required for live category browser flows')

  test('customer filters the live catalog by category and sees the category on product cards', async ({ page }) => {
    await signInWithToken(page, buyerToken, 'live-buyer', ['customer'])
    await page.goto(`${customerWeb}/`)
    await expect(page.getByRole('heading', { name: /好物与 AI 权益/ })).toBeVisible()
    await expect(page.getByRole('link', { name: new RegExp(homeProductName) }).last())
      .toContainText(`${homeCategory} · 燕麦白`)

    const [catalogResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/catalog/products' &&
          url.searchParams.get('category') === homeCategory
      }),
      page.getByLabel('商品品类').fill(homeCategory),
    ])
    expect(catalogResponse.status()).toBe(200)
    await expect(page.getByRole('link', { name: new RegExp(homeProductName) }).last()).toBeVisible()
    await expect(page.getByRole('link', { name: new RegExp(digitalProductName) })).toHaveCount(0)
  })

  test('operator uses live category summaries, filters, and on-behalf category drafts', async ({ page }) => {
    await signInWithToken(page, operatorToken, 'live-human-operator', ['platform-operator'])
    await page.goto(`${operationsWeb}/ops/products`)
    await expect(page.getByRole('heading', { name: '商品与品类运营' })).toBeVisible()
    await expect(page.getByRole('heading', { name: '多品类运营视图' })).toBeVisible()

    const homeCategoryButton = page.getByRole('button', {
      name: new RegExp(`^${escaped(homeCategory)} · 2`),
    })
    await expect(homeCategoryButton).toBeVisible()
    await expect(page.getByRole('button', {
      name: new RegExp(`^${escaped(digitalCategory)} · 1`),
    })).toBeVisible()

    const [categoryResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/products/operations' &&
          url.searchParams.get('category') === homeCategory
      }),
      homeCategoryButton.click(),
    ])
    expect(categoryResponse.status()).toBe(200)
    const operationsTable = page.locator('section.panel').filter({ hasText: '多品类运营视图' })
    await expect(operationsTable.locator('tr', { hasText: homeProductName })).toBeVisible()
    await expect(operationsTable.locator('tr', { hasText: draftProductName })).toBeVisible()
    await expect(operationsTable.locator('tr', { hasText: digitalProductName })).toHaveCount(0)

    const [statusResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/products/operations' && url.searchParams.get('status') === 'PUBLISHED'
      }),
      page.getByLabel('商品状态').selectOption('PUBLISHED'),
    ])
    expect(statusResponse.status()).toBe(200)
    await expect(operationsTable.locator('tr', { hasText: homeProductName })).toBeVisible()
    await expect(operationsTable.locator('tr', { hasText: draftProductName })).toHaveCount(0)

    const [allResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/products/operations' && !url.searchParams.has('category')
      }),
      page.getByRole('button', { name: '全部品类' }).click(),
    ])
    expect(allResponse.status()).toBe(200)

    const draftPanel = page.locator('section.panel').filter({ hasText: '运营代建商品草稿' })
    const opsDraftName = `运营代建品-${run}`
    await draftPanel.getByLabel('店铺 ID').fill(String(state.shopId))
    await draftPanel.getByLabel('名称').fill(opsDraftName)
    await draftPanel.getByLabel('规格').fill('2L')
    await draftPanel.getByLabel('品类').fill(opsDraftCategory)
    await draftPanel.getByLabel('价格（分）').fill('12900')
    const [createResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith('/api/products') && response.request().method() === 'POST'),
      draftPanel.getByRole('button', { name: '代建草稿' }).click(),
    ])
    expect(createResponse.status()).toBe(201)
    const created = (await createResponse.json()) as Product
    expect(created.category).toBe(opsDraftCategory)
    await expect(page.getByText(`已代建草稿 #${created.productId}（版本 ${created.version}）`)).toBeVisible()
    await expect(page.getByRole('button', {
      name: new RegExp(`^${escaped(opsDraftCategory)} · 1`),
    })).toBeVisible()
  })

  test('merchant creates and edits a live product category with buyer preview', async ({ page }) => {
    await signInWithToken(page, buyerToken, 'live-buyer', ['merchant-owner'])
    await page.goto(`${operationsWeb}/merchant/products`)
    await expect(page.getByRole('heading', { name: '商品与价格' })).toBeVisible()

    const createPanel = page.locator('section.panel').filter({ has: page.getByRole('heading', { name: '新建商品草稿' }) })
    const newName = `露营折叠椅-${run}`
    await createPanel.getByLabel('名称').fill(newName)
    await createPanel.getByLabel('规格').fill('橄榄绿')
    await createPanel.getByLabel('品类').fill(merchantCategory)
    await createPanel.getByLabel('价格（分）').fill('8800')
    const [createResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith('/api/products') && response.request().method() === 'POST'),
      createPanel.getByRole('button', { name: '创建草稿' }).click(),
    ])
    expect(createResponse.status()).toBe(201)
    const created = (await createResponse.json()) as Product
    expect(created.category).toBe(merchantCategory)
    await expect(page.getByText('草稿已创建')).toBeVisible()
    const createdRow = page.locator('tr', { hasText: newName })
    await expect(createdRow).toContainText(merchantCategory)

    await createdRow.getByRole('button', { name: '编辑' }).click()
    const editPanel = page.locator('section.panel').filter({
      has: page.getByRole('heading', { name: new RegExp(`编辑商品 #${created.productId}`) }),
    })
    await expect(editPanel).toBeVisible()
    await expect(editPanel.getByText(`${merchantCategory} · 橄榄绿`)).toBeVisible()
    await editPanel.getByLabel('品类').fill(merchantEditedCategory)
    await expect(editPanel.getByText(`${merchantEditedCategory} · 橄榄绿`)).toBeVisible()
    const [updateResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith(`/api/products/${created.productId}`) &&
        response.request().method() === 'PUT'),
      editPanel.getByRole('button', { name: '保存商品' }).click(),
    ])
    expect(updateResponse.ok()).toBeTruthy()
    const updated = (await updateResponse.json()) as Product
    expect(updated.category).toBe(merchantEditedCategory)
    await expect(page.locator('tr', { hasText: newName })).toContainText(merchantEditedCategory)
  })
})

import { expect, test } from '@playwright/test'
import { expectNoErrors, json, mockApi, signIn, trackPageErrors } from './support'

const OPS = 'http://localhost:5274'

type Product = {
  productId: number
  skuId: number
  shopId: number
  merchantId: number
  shopName: string
  name: string
  spec: string
  category: string
  aiProduct: boolean
  entitlementKind: string
  entitlementPlanRef: string
  priceCents: number
  priceVersion: number
  availableStock: number
  productVersion: number
  status: string
  version: number
}

function product(overrides: Partial<Product>): Product {
  return {
    productId: 101,
    skuId: 1001,
    shopId: 7,
    merchantId: 70,
    shopName: '山序器物',
    name: '蘑菇桌灯',
    spec: '燕麦白',
    category: '家居',
    aiProduct: false,
    entitlementKind: 'NONE',
    entitlementPlanRef: '',
    priceCents: 19900,
    priceVersion: 1,
    availableStock: 5,
    productVersion: 1,
    status: 'PUBLISHED',
    version: 2,
    ...overrides,
  }
}

test.describe('product category pages', () => {
  test('customer home filters products by category and shows the category on cards', async ({ page }) => {
    await signIn(page)
    const errors = trackPageErrors(page)
    const products = [
      product({ productId: 101, skuId: 1001, name: '蘑菇桌灯', spec: '燕麦白', category: '家居' }),
      product({ productId: 102, skuId: 1002, name: '降噪耳机', spec: '墨黑', category: '数码', priceCents: 39900 }),
    ]

    await mockApi(page, {
      'GET /api/content/columns': (route) => json(route, []),
      'GET /api/catalog/products': (route, _body, url) => {
        const category = url.searchParams.get('category')
        return json(route, category ? products.filter((item) => item.category === category) : products)
      },
      'POST /api/events': (route) => json(route, undefined, 204),
    })

    await page.goto('/')
    await expect(page.getByRole('heading', { name: /好物与 AI 权益/ })).toBeVisible()
    await expect(page.getByRole('link', { name: /蘑菇桌灯/ }).last()).toContainText('家居 · 燕麦白')
    await expect(page.getByRole('link', { name: /降噪耳机/ }).last()).toContainText('数码 · 墨黑')

    const categoryInput = page.getByLabel('商品品类')
    const [categoryResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/catalog/products' && url.searchParams.get('category') === '家居'
      }),
      categoryInput.fill('家居'),
    ])
    expect(categoryResponse.ok()).toBeTruthy()
    await expect(page.getByRole('link', { name: /蘑菇桌灯/ }).last()).toBeVisible()
    await expect(page.getByRole('link', { name: /降噪耳机/ })).toHaveCount(0)
    await expectNoErrors(page, errors)
  })

  test('operator filters the multi-category view and creates an on-behalf draft with a category', async ({ page }) => {
    await signIn(page, ['platform-operator'], 'ops-browser')
    const errors = trackPageErrors(page)
    let products = [
      product({ productId: 101, skuId: 1001, name: '蘑菇桌灯', category: '家居', status: 'PUBLISHED' }),
      product({ productId: 102, skuId: 1002, name: '实木边几', category: '家居', status: 'DRAFT' }),
      product({ productId: 103, skuId: 1003, name: '降噪耳机', category: '数码', status: 'PENDING_REVIEW' }),
    ]
    let createdBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/products/review-queue': (route) => json(route, products.filter((item) => item.status === 'PENDING_REVIEW')),
      'GET /api/products/operations': (route, _body, url) => {
        const category = url.searchParams.get('category')
        const status = url.searchParams.get('status')
        const q = url.searchParams.get('q')
        const filtered = products.filter((item) =>
          (!category || item.category === category) &&
          (!status || item.status === status) &&
          (!q || `${item.name} ${item.spec} ${item.category} ${item.shopId}`.includes(q)))
        const categories = [...new Set(products.map((item) => item.category))].map((name) => {
          const rows = products.filter((item) => item.category === name)
          return {
            category: name,
            total: rows.length,
            published: rows.filter((item) => item.status === 'PUBLISHED').length,
            pendingReview: rows.filter((item) => item.status === 'PENDING_REVIEW').length,
            draft: rows.filter((item) => item.status === 'DRAFT').length,
            delisted: rows.filter((item) => item.status === 'DELISTED').length,
          }
        })
        return json(route, { categories, products: filtered, total: filtered.length })
      },
      'POST /api/products': (route, body) => {
        createdBody = body as Record<string, unknown>
        const input = body as { shopId: number; name: string; spec: string; category: string; priceCents: number }
        const created = product({
          productId: 104,
          skuId: 1004,
          shopId: input.shopId,
          name: input.name,
          spec: input.spec,
          category: input.category,
          priceCents: input.priceCents,
          status: 'DRAFT',
          version: 1,
          availableStock: 0,
        })
        products = [...products, created]
        return json(route, created, 201)
      },
    })

    await page.goto(`${OPS}/ops/products`)
    await expect(page.getByRole('heading', { name: '商品与品类运营' })).toBeVisible()
    await expect(page.getByRole('heading', { name: '多品类运营视图' })).toBeVisible()
    await expect(page.getByRole('button', { name: /家居 · 2/ })).toBeVisible()
    await expect(page.getByRole('button', { name: /数码 · 1/ })).toBeVisible()
    await expect(page.getByRole('heading', { name: '待审核商品' })).toBeVisible()
    await expect(page.locator('tr', { hasText: '降噪耳机' }).first()).toContainText('数码')

    const [homeResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/products/operations' && url.searchParams.get('category') === '家居'
      }),
      page.getByRole('button', { name: /家居 · 2/ }).click(),
    ])
    expect(homeResponse.ok()).toBeTruthy()
    const operationsTable = page.locator('section.panel').filter({ hasText: '多品类运营视图' })
    await expect(operationsTable.locator('tr', { hasText: '蘑菇桌灯' })).toBeVisible()
    await expect(operationsTable.locator('tr', { hasText: '实木边几' })).toBeVisible()
    await expect(operationsTable.locator('tr', { hasText: '降噪耳机' })).toHaveCount(0)

    const [filterResponse] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url())
        return url.pathname === '/api/products/operations' && url.searchParams.get('status') === 'DRAFT'
      }),
      page.getByLabel('商品状态').selectOption('DRAFT'),
    ])
    expect(filterResponse.ok()).toBeTruthy()
    await expect(operationsTable.locator('tr', { hasText: '实木边几' })).toBeVisible()
    await expect(operationsTable.locator('tr', { hasText: '蘑菇桌灯' })).toHaveCount(0)

    const draftPanel = page.locator('section.panel').filter({ hasText: '运营代建商品草稿' })
    await draftPanel.getByLabel('店铺 ID').fill('7')
    await draftPanel.getByLabel('名称').fill('宠物饮水机')
    await draftPanel.getByLabel('规格').fill('2L')
    await draftPanel.getByLabel('品类').fill('宠物')
    await draftPanel.getByLabel('价格（分）').fill('12900')
    const [createResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith('/api/products') && response.request().method() === 'POST'),
      draftPanel.getByRole('button', { name: '代建草稿' }).click(),
    ])
    expect(createResponse.status()).toBe(201)
    expect(createdBody).toMatchObject({ shopId: 7, name: '宠物饮水机', spec: '2L', category: '宠物', priceCents: 12900 })
    await expect(page.getByText('已代建草稿 #104（版本 1）')).toBeVisible()
    await expect(page.getByRole('button', { name: /宠物 · 1/ })).toBeVisible()
    await expectNoErrors(page, errors)
  })

  test('merchant creates and edits a draft category with buyer preview', async ({ page }) => {
    await signIn(page, ['merchant-owner'], 'merchant-browser')
    const errors = trackPageErrors(page)
    let products = [
      product({ productId: 101, skuId: 1001, name: '蘑菇桌灯', spec: '燕麦白', category: '家居', status: 'DRAFT', version: 1 }),
    ]
    let createBody: Record<string, unknown> | undefined
    let updateBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/me/shops': (route) => json(route, [{ shopId: 7, name: '山序器物' }]),
      'GET /api/products': (route) => json(route, products),
      'POST /api/products': (route, body) => {
        createBody = body as Record<string, unknown>
        const input = body as { name: string; spec: string; category: string; priceCents: number }
        const created = product({
          productId: 102,
          skuId: 1002,
          name: input.name,
          spec: input.spec,
          category: input.category,
          priceCents: input.priceCents,
          status: 'DRAFT',
          version: 1,
        })
        products = [...products, created]
        return json(route, created, 201)
      },
      'PUT /api/products/102': (route, body) => {
        updateBody = body as Record<string, unknown>
        const input = body as { name: string; spec: string; category: string; expectedVersion: number }
        products = products.map((item) =>
          item.productId === 102
            ? { ...item, name: input.name, spec: input.spec, category: input.category, version: input.expectedVersion + 1 }
            : item,
        )
        return json(route, products.find((item) => item.productId === 102))
      },
    })

    await page.goto(`${OPS}/merchant/products`)
    await expect(page.getByRole('heading', { name: '商品与价格' })).toBeVisible()
    await expect(page.locator('tr', { hasText: '蘑菇桌灯' })).toContainText('家居')

    const createPanel = page.locator('section.panel').filter({ has: page.getByRole('heading', { name: '新建商品草稿' }) })
    await createPanel.getByLabel('名称').fill('露营折叠椅')
    await createPanel.getByLabel('规格').fill('橄榄绿')
    await createPanel.getByLabel('品类').fill('户外')
    await createPanel.getByLabel('价格（分）').fill('8800')
    const [createResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith('/api/products') && response.request().method() === 'POST'),
      createPanel.getByRole('button', { name: '创建草稿' }).click(),
    ])
    expect(createResponse.status()).toBe(201)
    expect(createBody).toMatchObject({ shopId: 7, name: '露营折叠椅', spec: '橄榄绿', category: '户外', priceCents: 8800 })
    await expect(page.getByText('草稿已创建')).toBeVisible()
    const createdRow = page.locator('tr', { hasText: '露营折叠椅' })
    await expect(createdRow).toContainText('户外')

    await createdRow.getByRole('button', { name: '编辑' }).click()
    const editPanel = page.locator('section.panel').filter({ has: page.getByRole('heading', { name: /编辑商品 #102/ }) })
    await expect(editPanel).toBeVisible()
    await expect(editPanel.getByText('户外 · 橄榄绿')).toBeVisible()
    await editPanel.getByLabel('品类').fill('宠物')
    await expect(editPanel.getByText('宠物 · 橄榄绿')).toBeVisible()
    const [updateResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith('/api/products/102') && response.request().method() === 'PUT'),
      editPanel.getByRole('button', { name: '保存商品' }).click(),
    ])
    expect(updateResponse.ok()).toBeTruthy()
    expect(updateBody).toMatchObject({ expectedVersion: 1, name: '露营折叠椅', spec: '橄榄绿', category: '宠物' })
    await expect(page.getByText('商品 #102 已保存（版本 2）')).toBeVisible()
    await expect(page.locator('tr', { hasText: '露营折叠椅' })).toContainText('宠物')
    await expectNoErrors(page, errors)
  })
})

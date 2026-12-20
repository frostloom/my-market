import { expect, test } from '@playwright/test'
import { signInWithToken } from './support'

const token = process.env.E2E_LIVE_BUYER_TOKEN ?? ''
const edge = process.env.E2E_LIVE_EDGE_URL || 'http://127.0.0.1:28091'
const trade = process.env.E2E_LIVE_TRADE_URL || 'http://127.0.0.1:28092'

test.describe('customer web against the live commerce stack', () => {
  test.skip(!token, 'E2E_LIVE_BUYER_TOKEN is required for the live browser flow')

  test('previews and confirms a checkout with a real address snapshot', async ({ page, request }) => {
    const auth = { Authorization: `Bearer ${token}` }
    const addressDetail = `实时地址 ${Date.now()}`
    const addressResponse = await request.post(`${edge}/api/me/addresses`, {
      headers: auth,
      data: {
        recipient: '实时买家',
        phone: '13800000000',
        province: '浙江省',
        city: '杭州市',
        district: '西湖区',
        detail: addressDetail,
        label: '实时验收',
        isDefault: true,
        expectedVersion: null,
        subjectId: null,
      },
    })
    expect(addressResponse.ok()).toBeTruthy()
    const address = await addressResponse.json()

    const productsResponse = await request.get(`${trade}/api/catalog/products`, { headers: auth })
    expect(productsResponse.ok()).toBeTruthy()
    const products = (await productsResponse.json()) as Array<{ productId: number; availableStock: number }>
    const product = products.find((row) => row.availableStock > 0)
    expect(product, 'live stack needs at least one stocked published product').toBeTruthy()
    const addResponse = await request.post(`${trade}/api/cart/lines`, {
      headers: auth,
      data: { productId: product!.productId, quantity: 1, operationId: `live-browser-${Date.now()}` },
    })
    expect(addResponse.ok()).toBeTruthy()

    await signInWithToken(page, token)
    await page.goto('http://localhost:5273/checkout')
    await expect(page.getByRole('heading', { name: '确认订单' })).toBeVisible()
    await expect(page.getByText(addressDetail)).toBeVisible()
    await expect(page.getByRole('radio').first()).toBeChecked()
    await page.getByRole('button', { name: '生成预览' }).click()
    await expect(page.getByText(addressDetail).first()).toBeVisible()
    await page.getByRole('button', { name: '确认下单' }).click()

    await expect(page).toHaveURL(/\/orders\/\d+$/)
    await expect(page.getByRole('heading', { name: /订单 #\d+/ })).toBeVisible()
    await expect(page.getByRole('heading', { name: '收货地址' })).toBeVisible()
    await expect(page.getByText(new RegExp(addressDetail))).toBeVisible()
    expect(address.addressId).toBeGreaterThan(0)
  })
})

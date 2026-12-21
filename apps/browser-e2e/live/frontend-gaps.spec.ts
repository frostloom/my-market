import { expect, test } from '@playwright/test'
import { signInWithToken } from './support'

const buyerToken = process.env.E2E_LIVE_BUYER_TOKEN ?? ''
const operatorToken = process.env.E2E_LIVE_OPERATOR_TOKEN ?? ''
const customerWeb = (process.env.E2E_LIVE_CUSTOMER_WEB_URL ?? '').replace(/\/$/, '')
const operationsWeb = (process.env.E2E_LIVE_OPERATIONS_WEB_URL ?? '').replace(/\/$/, '')
const seckillGoodsId = process.env.E2E_LIVE_SECKILL_GOODS_ID ?? ''

test.describe('built web images against the Kind live stack', () => {
  test.skip(!buyerToken || !operatorToken || !customerWeb || !operationsWeb,
    'Built web URLs and buyer/operator tokens are required for the Kind browser flows')

  test('customer web renders workspace billing, messaging socket and tracking routes', async ({ page }) => {
    test.setTimeout(90_000)
    await signInWithToken(page, buyerToken, 'live-buyer', ['customer'])
    await page.goto(`${customerWeb}/workspace`)
    await expect(page.getByRole('heading', { name: '工作空间与用量' })).toBeVisible()
    const workspaceButton = page.getByRole('button', { name: /PERSONAL/ }).first()
    await expect(workspaceButton).toBeVisible()
    await workspaceButton.click()
    await expect(page.getByRole('heading', { name: '费用与权益' })).toBeVisible()
    await expect(page.getByText('账本余额')).toBeVisible()
    const voucherInput = page.getByPlaceholder('输入余额兑换码 AGV-...')
    await expect(voucherInput).toBeVisible()
    await voucherInput.fill('INVALID-BROWSER-CODE')
    const [redeemResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().includes('/api/ai/workspaces/') &&
        response.url().endsWith('/redeem') &&
        response.request().method() === 'POST'),
      page.getByRole('button', { name: '兑换余额' }).click(),
    ])
    expect(redeemResponse.status()).toBe(400)

    const ticketResponsePromise = page.waitForResponse((response) =>
      response.url().endsWith('/api/messaging/socket-ticket') &&
      response.request().method() === 'POST')
    const socketPromise = page.waitForEvent('websocket', { timeout: 15_000 })
    await page.goto(`${customerWeb}/messages`)
    await expect(page.getByRole('heading', { name: '店铺会话' })).toBeVisible()
    const ticketResponse = await ticketResponsePromise
    expect(ticketResponse.status()).toBe(200)
    const socket = await socketPromise
    expect(socket.url()).toContain('/api/messaging/socket?ticket=')

    const trackingResponsePromise = page.waitForResponse((response) =>
      response.url().endsWith('/api/orders/1/tracking'))
    await page.goto(`${customerWeb}/orders/1/track`)
    await expect(page.getByRole('heading', { name: '订单 #1' })).toBeVisible()
    const trackingResponse = await trackingResponsePromise
    expect([403, 404]).toContain(trackingResponse.status())
  })

  test('operations web creates and stops a seckill activity through the nginx admin rewrite', async ({ page, request }) => {
    test.skip(!seckillGoodsId, 'E2E_LIVE_SECKILL_GOODS_ID is required to create a real seckill activity')
    await signInWithToken(page, operatorToken, 'live-human-operator', ['platform-operator'])
    await page.goto(`${operationsWeb}/ops/seckill`)
    await expect(page.getByRole('heading', { name: '秒杀运营' })).toBeVisible()
    await expect(page.getByRole('heading', { name: '创建秒杀活动' })).toBeVisible()
    await page.getByLabel('商品 ID').fill(seckillGoodsId)
    await page.getByLabel('商品销售版本').fill('0')
    await page.getByLabel('秒杀价（分）').fill('900')
    await page.getByLabel('分配库存').fill('1')
    const [createResponse] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().endsWith('/api/seckill/admin/activities') &&
        response.request().method() === 'POST'),
      page.getByRole('button', { name: '创建活动' }).click(),
    ])
    expect(createResponse.status()).toBe(200)
    const created = await createResponse.json() as { activity_id: number; promotion_version: number }
    expect(created.activity_id).toBeGreaterThan(0)
    expect(created.promotion_version).toBeGreaterThan(0)
    await expect(page.getByText(`秒杀活动 #${created.activity_id} 已创建`)).toBeVisible()

    const stopResponse = await request.post(
      `${operationsWeb}/api/seckill/admin/activities/${created.activity_id}/stop`,
      {
        headers: { Authorization: `Bearer ${operatorToken}` },
        data: { expected_promotion_version: created.promotion_version },
      },
    )
    expect(stopResponse.status()).toBe(200)
    const stopped = await stopResponse.json() as { activity_id: number }
    expect(stopped.activity_id).toBe(created.activity_id)
  })
})

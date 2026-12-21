import { expect, test } from '@playwright/test'
import { expectNoErrors, json, mockApi, signIn, trackPageErrors } from './support'

const product = {
  productId: 101,
  skuId: 1001,
  shopId: 2,
  merchantId: 20,
  shopName: '山序器物',
  name: '蘑菇桌灯',
  spec: '燕麦白',
  aiProduct: false,
  entitlementKind: 'NONE',
  entitlementPlanRef: '',
  priceCents: 19900,
  priceVersion: 1,
  availableStock: 5,
  productVersion: 1,
}

type Address = {
  addressId: number
  recipient: string
  phone: string
  province: string
  city: string
  district: string
  detail: string
  label: string
  isDefault: boolean
}

const defaultAddress: Address = {
  addressId: 2,
  recipient: '张三',
  phone: '13800000000',
  province: '浙江省',
  city: '杭州市',
  district: '西湖区',
  detail: '文三路 1 号',
  label: '家',
  isDefault: true,
}

const secondAddress: Address = {
  addressId: 1,
  recipient: '李四',
  phone: '13900000000',
  province: '上海市',
  city: '上海市',
  district: '浦东新区',
  detail: '世纪大道 2 号',
  label: '公司',
  isDefault: false,
}

test.describe('customer web browser flow', () => {
  test('browses a column product, adds to cart, and confirms with the default address snapshot', async ({ page }) => {
    await signIn(page)
    const errors = trackPageErrors(page)
    let cart = {
      cartVersion: 1,
      shippingCents: 800,
      payableCents: 0,
      lines: [] as Array<Record<string, unknown>>,
    }
    let previewBody: Record<string, unknown> | undefined
    let confirmBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/content/columns': (route) =>
        json(route, [
          {
            columnId: 1,
            name: '首页精选',
            slug: 'home-featured',
            description: '每日推荐',
            products: [product],
          },
        ]),
      'GET /api/catalog/products': (route) => json(route, [product]),
      'GET /api/catalog/products/101': (route) => json(route, product),
      'GET /api/me/favorites': (route) => json(route, []),
      'GET /api/shops/2/reviews': (route) => json(route, []),
      'POST /api/cart/lines': (route, body) => {
        const add = body as { productId: number; quantity: number; operationId: string }
        expect(add.productId).toBe(101)
        expect(add.quantity).toBe(1)
        expect(add.operationId).toBeTruthy()
        cart = {
          cartVersion: 2,
          shippingCents: 800,
          payableCents: 20700,
          lines: [
            {
              lineId: 1,
              skuId: 1001,
              productName: '蘑菇桌灯',
              quantity: 1,
              unitPriceCents: 19900,
            },
          ],
        }
        return json(route, cart)
      },
      'GET /api/cart': (route) => json(route, cart),
      'GET /api/me/coupons': (route) => json(route, { coupons: [], offers: [] }),
      'GET /api/me/addresses': (route) => json(route, [secondAddress, defaultAddress]),
      'GET /api/ai/workspaces': (route) => json(route, []),
      'POST /api/checkout/preview': (route, body) => {
        previewBody = body as Record<string, unknown>
        return json(route, {
          previewId: 88,
          hash: 'preview-hash',
          payableCents: 20700,
          discountCents: 0,
          expiresAt: '2026-12-18T12:00:00Z',
          shippingAddress: defaultAddress,
        })
      },
      'POST /api/checkout/confirm': (route, body) => {
        confirmBody = body as Record<string, unknown>
        return json(route, { orderId: 9001 })
      },
      'GET /api/orders/9001': (route) =>
        json(route, {
          orderId: 9001,
          status: 'PENDING_PAYMENT',
          payableCents: 20700,
          quoteVersion: 2,
          createdAt: '2026-12-18T10:00:00Z',
          shippingAddress: defaultAddress,
          lines: [
            {
              lineId: 1,
              skuId: 1001,
              productName: '蘑菇桌灯',
              quantity: 1,
              allocatedCents: 19900,
              fulfilmentState: 'PENDING',
            },
          ],
        }),
      'POST /api/events': (route) => json(route, undefined, 204),
    })

    await page.goto('/')
    await expect(page.getByRole('heading', { name: /好物与 AI 权益/ })).toBeVisible()
    await expect(page.getByRole('heading', { name: '首页精选' })).toBeVisible()
    await page.getByRole('link', { name: /蘑菇桌灯/ }).first().click()

    await expect(page).toHaveURL(/\/products\/101$/)
    await expect(page.getByRole('heading', { name: '蘑菇桌灯' })).toBeVisible()
    await page.getByRole('button', { name: '加入购物车' }).click()

    await expect(page).toHaveURL(/\/cart$/)
    await expect(page.getByRole('heading', { name: '我的购物车' })).toBeVisible()
    await expect(page.getByText('¥207.00').first()).toBeVisible()
    await page.getByRole('link', { name: '去结算' }).click()

    await expect(page).toHaveURL(/\/checkout$/)
    await expect(page.getByRole('heading', { name: '确认订单' })).toBeVisible()
    const radios = page.getByRole('radio')
    await expect(radios).toHaveCount(2)
    await expect(radios.nth(1)).toBeChecked()
    await page.getByRole('button', { name: '生成预览' }).click()

    await expect(page.getByText('文三路 1 号').first()).toBeVisible()
    expect(previewBody?.addressId).toBe(2)
    await page.getByRole('button', { name: '确认下单' }).click()

    await expect(page).toHaveURL(/\/orders\/9001$/)
    await expect(page.getByRole('heading', { name: '订单 #9001' })).toBeVisible()
    await expect(page.getByRole('heading', { name: '收货地址' })).toBeVisible()
    await expect(page.getByText(/张三 13800000000/)).toBeVisible()
    await expect(page.getByText(/浙江省杭州市西湖区文三路 1 号/)).toBeVisible()
    expect(confirmBody).toMatchObject({ previewId: 88, previewHash: 'preview-hash' })
    await expectNoErrors(page, errors)
  })

  test('account page creates an address and renders it in the address book', async ({ page }) => {
    await signIn(page)
    const errors = trackPageErrors(page)
    let addresses: Address[] = [defaultAddress]

    await mockApi(page, {
      'GET /api/me/context': (route) =>
        json(route, { subject: 'browser-buyer', displayName: '验收买家', shops: [{ shopId: 7, name: '山序器物' }] }),
      'GET /api/me/profile': (route) =>
        json(route, { displayName: '验收买家', email: 'buyer@example.com', phone: '13800000000', avatarUrl: '' }),
      'GET /api/me/addresses': (route) => json(route, addresses),
      'GET /api/me/favorites': (route) => json(route, []),
      'POST /api/me/addresses': (route, body) => {
        const created: Address = { ...(body as Omit<Address, 'addressId'>), addressId: 3, isDefault: true }
        addresses = [...addresses, created]
        return json(route, created, 201)
      },
      'POST /api/events': (route) => json(route, undefined, 204),
    })

    await page.goto('/account')
    await expect(page.getByRole('heading', { name: '我的资料、地址与收藏' })).toBeVisible()
    await expect(page.getByText('山序器物').first()).toBeVisible()
    await expect(page.getByText('文三路 1 号')).toBeVisible()

    await page.getByLabel('收件人').fill('王五')
    await page.getByLabel('电话').fill('13700000000')
    await page.getByLabel('省').fill('江苏省')
    await page.getByLabel('市').fill('南京市')
    await page.getByLabel('区').fill('鼓楼区')
    await page.getByLabel('详细地址').fill('中山北路 3 号')
    await page.getByLabel('标签').fill('新址')
    await page.getByRole('button', { name: '添加地址' }).click()

    await expect(page.getByText('中山北路 3 号')).toBeVisible()
    await expect(page.getByText('王五')).toBeVisible()
    await expectNoErrors(page, errors)
  })

  test('assistant shows confirmation cards, requires a second confirmation, and submits the action', async ({ page }) => {
    await signIn(page)
    const errors = trackPageErrors(page)
    let actionBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/ai/workspaces': (route) => json(route, { items: [] }),
      'POST /api/ai/assistant/chat': (route) =>
        route.fulfill({
          status: 200,
          contentType: 'text/event-stream',
          body: [
            'event: meta',
            'data: {"session_id":"sess-1"}',
            '',
            'event: done',
            'data: {"session_id":"sess-1","reply":"已准备退款，请确认。","pending_confirm":true,"pending_preview":"为订单 #9 退款 ¥19.90","pending_tool":"request_refund","pending_action":{"action_id":"act-1","tool":"request_refund","display_name":"提交退款","preview":"为订单 #9 退款 ¥19.90","status":"pending_confirmation","irreversible":true}}',
            '',
            '',
          ].join('\n'),
        }),
      'POST /api/ai/assistant/actions': (route, body) => {
        actionBody = body as Record<string, unknown>
        return json(route, {
          session_id: 'sess-1',
          reply: '退款已提交',
          pending_confirm: false,
          pending_preview: '',
          pending_tool: '',
          pending_action: null,
        })
      },
    })

    await page.goto('/assistant')
    await expect(page.getByRole('heading', { name: '商城与账户助手' })).toBeVisible()
    await page.getByPlaceholder('发消息给 AI 客服').fill('帮我申请退款')
    await page.getByRole('button', { name: '发送' }).click()
    await expect(page.getByText('已准备退款，请确认。')).toBeVisible()
    await expect(page.getByText('提交退款')).toBeVisible()
    await page.getByRole('button', { name: '确认', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '确认不可逆操作' })
    await expect(dialog).toBeVisible()
    expect(actionBody).toBeUndefined()
    await dialog.getByRole('button', { name: '我已知晓，确认执行' }).click()
    await expect(page.getByText('退款已提交')).toBeVisible()
    expect(actionBody).toMatchObject({
      session_id: 'sess-1',
      action_id: 'act-1',
      decision: 'confirm',
      acknowledged_irreversible: true,
      confirmation_level: 2,
    })
    await expectNoErrors(page, errors)
  })

  test('seckill buyer buys an activity and refreshes reservation status', async ({ page }) => {
    await signIn(page)
    const errors = trackPageErrors(page)
    let reservationCalls = 0

    await mockApi(page, {
      'GET /api/seckill/activities': (route) =>
        json(route, {
          items: [
            {
              id: 7,
              goods: { name: '蘑菇桌灯', spec: '燕麦白' },
              seckill_price_cent: 990,
              remain: 3,
            },
          ],
        }),
      'POST /api/seckill/7/buy': (route) =>
        json(route, { voucher: 'S202612211200000001', status: 'queued' }, 202),
      'GET /api/seckill/7/reservation': (route) => {
        reservationCalls += 1
        return json(route, reservationCalls === 1
          ? { voucher: 'S202612211200000001', status: 'queued' }
          : { voucher: 'S202612211200000001', status: 'paid', order_no: 'S202612211200000001' })
      },
    })

    await page.goto('/seckill')
    await expect(page.getByRole('heading', { name: '限时秒杀' })).toBeVisible()
    await expect(page.getByText('蘑菇桌灯')).toBeVisible()
    await page.getByRole('button', { name: '立即抢购' }).click()
    await expect(page.getByText('排队中')).toBeVisible()
    await expect(page.getByText('凭证：S202612211200000001')).toBeVisible()
    await page.getByRole('button', { name: '刷新结果' }).click()
    await expect(page.getByText('已支付')).toBeVisible()
    await expect(page.getByText('订单号：S202612211200000001')).toBeVisible()
    await expectNoErrors(page, errors)
  })
})

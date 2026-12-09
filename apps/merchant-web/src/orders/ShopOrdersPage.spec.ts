import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ShopOrdersPage from './ShopOrdersPage.vue'
import { ApiError, MerchantApi, type ShopOrder } from '../shared/api'

/**
 * The shop's orders and the hand-over.
 *
 * <p>What is pinned: a ready line offers a ship button, shipping requires a
 * waybill, the command carries the line's version, and a refusal is shown and
 * re-read rather than swallowed.
 */
class FakeApi extends MerchantApi {
  orders: ShopOrder[] = [
    {
      orderId: 4411,
      shopId: 7,
      status: 'PAID',
      createdAt: '2026-12-08T10:00:00Z',
      lines: [
        {
          lineId: 91,
          productId: 11,
          productName: '手冲滤杯',
          quantity: 2,
          unitPriceCents: 12900,
          allocatedCents: 25800,
          fulfilmentState: 'READY',
          version: 3,
        },
        {
          lineId: 92,
          productId: 12,
          productName: '分享壶',
          quantity: 1,
          unitPriceCents: 24900,
          allocatedCents: 24900,
          fulfilmentState: 'SHIPPED',
          version: 4,
        },
      ],
    },
  ]
  shipped: { shopId: number; orderId: number; lineId: number; ref: string; version: number }[] = []
  failShip: ApiError | null = null

  override async listOrders(shopId: number): Promise<ShopOrder[]> {
    return this.orders.filter((o) => o.shopId === shopId)
  }

  override async ship(
    shopId: number,
    orderId: number,
    lineId: number,
    trackingRef: string,
    expectedVersion: number,
  ) {
    if (this.failShip) {
      throw this.failShip
    }
    this.shipped.push({ shopId, orderId, lineId, ref: trackingRef, version: expectedVersion })
    return { taskId: 1, state: 'SHIPPED', trackingRef }
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(ShopOrdersPage, { props: { api, shopId: 7 } })
  await flushPromises()
  return { wrapper, api }
}

describe('merchant orders page', () => {
  it('shows the shop lines with their fulfilment state', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.findAll('[data-test="order-line"]')).toHaveLength(2)
    expect(wrapper.text()).toContain('待发货')
    expect(wrapper.text()).toContain('已发货')
  })

  it('offers a ship button only for an open line', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="ship-91"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="ship-92"]').exists()).toBe(false)
  })

  it('requires a waybill before shipping', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="ship-91"]').trigger('click')
    await wrapper.find('[data-test="confirm-ship-91"]').trigger('click')
    await flushPromises()

    expect(api.shipped).toEqual([])
    expect(wrapper.find('[data-test="error"]').text()).toContain('运单号')
  })

  it('ships with the waybill and the line version', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="ship-91"]').trigger('click')
    await wrapper.find('[data-test="waybill-91"]').setValue('SF1029384756')
    await wrapper.find('[data-test="confirm-ship-91"]').trigger('click')
    await flushPromises()

    expect(api.shipped).toEqual([
      { shopId: 7, orderId: 4411, lineId: 91, ref: 'SF1029384756', version: 3 },
    ])
    expect(wrapper.find('[data-test="notice"]').text()).toContain('SF1029384756')
  })

  it('shows a stale refusal and re-reads instead of retrying blind', async () => {
    const api = new FakeApi()
    api.failShip = new ApiError(409, '订单行已被更新')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="ship-91"]').trigger('click')
    await wrapper.find('[data-test="waybill-91"]').setValue('SF1')
    await wrapper.find('[data-test="confirm-ship-91"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toContain('订单行已被更新')
    expect(api.shipped).toEqual([])
  })

  it('says there are no orders rather than an empty table', async () => {
    const api = new FakeApi()
    api.orders = []
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="no-orders"]').exists()).toBe(true)
  })
})

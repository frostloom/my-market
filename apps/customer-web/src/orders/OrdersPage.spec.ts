import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OrdersPage from './OrdersPage.vue'
import { ApiClient, ApiError, type AfterSaleRequest, type Order } from '../shared/api'

/**
 * The orders page offers a refund only where the server would accept one, and
 * shows a refusal rather than swallowing it.
 */
class FakeApi extends ApiClient {
  orders: Order[] = []
  failRefund: ApiError | null = null
  refunds: string[] = []

  override async listOrders(): Promise<Order[]> {
    return this.orders
  }

  override async requestAfterSale(
    lineId: string,
    _quantity: number,
    _reason: string,
    _operationId: string,
  ): Promise<AfterSaleRequest> {
    if (this.failRefund) {
      throw this.failRefund
    }
    this.refunds.push(lineId)
    return { requestId: 1, lineId: Number(lineId), status: 'REQUESTED' }
  }
}

const paidOrder: Order = {
  orderId: '100',
  merchantOrderIds: ['m-1'],
  payableCents: 12900,
  status: 'PAID',
  lines: [
    {
      lineId: '5',
      skuId: 5,
      productId: 5,
      shopId: 1,
      quantity: 1,
      unitPriceCents: 12900,
      allocatedCents: 12900,
    },
  ],
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(OrdersPage, { props: { api, operationId: () => 'op-1' } })
  await flushPromises()
  return { wrapper, api }
}

describe('orders page', () => {
  it('shows the status label and the payable amount', async () => {
    const api = new FakeApi()
    api.orders = [paidOrder]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="status"]').text()).toBe('已支付')
    expect(wrapper.find('[data-test="payable"]').text()).toBe('¥129.00')
  })

  it('offers a refund on a paid order line', async () => {
    const api = new FakeApi()
    api.orders = [paidOrder]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="refund-5"]').exists()).toBe(true)
  })

  it('does not offer a refund on an unpaid order', async () => {
    const api = new FakeApi()
    api.orders = [{ ...paidOrder, status: 'PENDING_PAYMENT' }]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="refund-5"]').exists()).toBe(false)
  })

  it('submits the request and reports it was accepted', async () => {
    const api = new FakeApi()
    api.orders = [paidOrder]
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="refund-5"]').trigger('click')
    await flushPromises()
    expect(api.refunds).toEqual(['5'])
    expect(wrapper.find('[data-test="notice"]').text()).toContain('REQUESTED')
  })

  it('shows a refusal instead of claiming success', async () => {
    const api = new FakeApi()
    api.orders = [paidOrder]
    api.failRefund = new ApiError(409, '已超过售后期限')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="refund-5"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="error"]').text()).toBe('已超过售后期限')
    expect(wrapper.find('[data-test="notice"]').exists()).toBe(false)
  })

  it('shows an empty state rather than a blank page', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="no-orders"]').exists()).toBe(true)
  })
})

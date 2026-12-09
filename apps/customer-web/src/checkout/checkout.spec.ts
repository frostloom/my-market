import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import CheckoutFlow from './CheckoutFlow.vue'
import { ApiClient, ApiError, type Cart, type Order } from '../shared/api'

/**
 * The customer vertical: cart → coupon-less checkout → order.
 *
 * <p>Each test names the behaviour a regression would break. The API client is
 * a fake, but it is a fake of the wire contract — request paths, bodies and
 * the error shape — not of the components, so a component that stops sending
 * the operation key or starts trusting a client-side total fails here.
 */
class FakeApi extends ApiClient {
  cart: Cart = {
    cartId: 'cart-1',
    lines: [
      { lineId: 'line-1', productName: '机械键盘', unitPriceCents: 29900, quantity: 1 },
      { lineId: 'line-2', productName: '腕托', unitPriceCents: 4900, quantity: 2 },
    ],
    // Lines sum to 39700; shipping makes the server's payable 42700. The
    // difference is what proves the page shows the server's total.
    shippingCents: 3000,
    payableCents: 42700,
  }
  orders: Record<string, Order> = {}
  failCheckout: ApiError | null = null
  calls: { path: string; body: unknown }[] = []

  override async getCart(): Promise<Cart> {
    this.calls.push({ path: '/api/cart', body: null })
    return this.cart
  }

  override async checkout(cartId: string, operationId: string): Promise<Order> {
    this.calls.push({ path: '/api/checkout', body: { cartId, operationId } })
    if (this.failCheckout) {
      throw this.failCheckout
    }
    const order: Order = {
      orderId: 'order-1',
      merchantOrderIds: ['merchant-order-1'],
      payableCents: this.cart.payableCents,
      status: 'PENDING_PAYMENT',
    }
    this.orders[order.orderId] = order
    return order
  }

  override async getOrder(orderId: string): Promise<Order> {
    this.calls.push({ path: `/api/orders/${orderId}`, body: null })
    return this.orders[orderId]
  }
}

/** A client whose cart read never answers. */
class HangingApi extends FakeApi {
  override async getCart(): Promise<Cart> {
    return new Promise<Cart>(() => {})
  }
}

function mountFlow(api: FakeApi) {
  return mount(CheckoutFlow, { props: { api, operationId: () => 'op-1' } })
}

describe('checkout', () => {
  /**
   * The bound Review Focus case for this task: a customer completes a
   * coupon-less checkout and reaches the order page with the server's total.
   *
   * <p>Fails if the flow skips the cart, if it lets the client compute the
   * total, or if the order view is not reached after a successful checkout.
   */
  it('customerCompletesNoCouponCheckout', async () => {
    const api = new FakeApi()
    const wrapper = mountFlow(api)
    await flushPromises()

    expect(wrapper.text()).toContain('机械键盘')
    // The payable total is what the server said, never a client sum.
    expect(wrapper.get('[data-test="payable"]').text()).toContain('427.00')

    await wrapper.get('[data-test="checkout"]').trigger('click')
    await flushPromises()

    expect(api.calls).toContainEqual({
      path: '/api/checkout',
      body: { cartId: 'cart-1', operationId: 'op-1' },
    })
    expect(wrapper.text()).toContain('order-1')
    expect(wrapper.text()).toContain('待支付')
  })

  /**
   * Fails if a retried checkout invents a second order. The operation id is
   * the idempotency key, so the client reuses it and the server returns the
   * original order.
   */
  /**
   * Fails if a retried checkout invents a second command key. The operation
   * id is the idempotency key, so a retry after a failure reuses it and the
   * server converges on one order instead of creating another.
   */
  it('aRetriedCheckoutReusesTheOperationId', async () => {
    const api = new FakeApi()
    api.failCheckout = new ApiError(503, '库存服务暂时不可用')
    const wrapper = mountFlow(api)
    await flushPromises()

    await wrapper.get('[data-test="checkout"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="checkout"]').trigger('click')
    await flushPromises()

    const checkouts = api.calls.filter((call) => call.path === '/api/checkout')
    expect(checkouts.map((call) => (call.body as { operationId: string }).operationId))
      .toEqual(['op-1', 'op-1'])
  })

  /**
   * Fails if a refused checkout is shown as success. The server's message is
   * what the buyer sees, and no order page appears.
   */
  it('aRefusedCheckoutShowsTheServersMessage', async () => {
    const api = new FakeApi()
    api.failCheckout = new ApiError(409, '库存不足')
    const wrapper = mountFlow(api)
    await flushPromises()

    await wrapper.get('[data-test="checkout"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="error"]').text()).toContain('库存不足')
    expect(wrapper.find('[data-test="order"]').exists()).toBe(false)
  })

  /**
   * Fails if the cart is rendered before the server answers. The cart loads on
   * arrival — a cart page that opened empty would tell the buyer their cart is
   * empty — but "empty" is only correct once the server has said so.
   */
  it('theCartIsNotRenderedBeforeTheServerAnswers', async () => {
    const wrapper = mountFlow(new HangingApi())

    expect(wrapper.find('[data-test="cart-empty"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="checkout"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('正在读取购物车')
  })

  it('an empty cart answers only after the read', async () => {
    const api = new FakeApi()
    api.cart = { cartId: 'cart-1', lines: [], shippingCents: 0, payableCents: 0 }
    const wrapper = mountFlow(api)
    await flushPromises()

    expect(wrapper.find('[data-test="cart-empty"]').exists()).toBe(true)
    // Nothing to pay for: the button must not invite a checkout.
    expect(wrapper.get('[data-test="checkout"]').attributes('disabled')).toBeDefined()
  })
})

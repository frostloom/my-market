import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import App from './App.vue'
import { ApiClient, type Cart, type Product } from './shared/api'

/**
 * The customer app's navigation.
 *
 * <p>Each test names the behaviour a regression would break: a route that stops
 * rendering its screen, or a nav button that does not change the hash (which
 * would break the back button).
 */
class FakeApi extends ApiClient {
  override async listProducts(): Promise<Product[]> {
    return []
  }

  override async getCart(): Promise<Cart> {
    return { cartId: 'c', lines: [], shippingCents: 0, payableCents: 0 }
  }

  override async listOrders() {
    return []
  }

  override async get<T>(path: string): Promise<T> {
    if (path === '/api/me/coupons') {
      return { coupons: [] } as unknown as T
    }
    throw new Error(`unexpected GET ${path}`)
  }
}

async function mountedAt(hash: string) {
  window.location.hash = hash
  const wrapper = mount(App, { props: { api: new FakeApi() } })
  await flushPromises()
  return wrapper
}

afterEach(() => {
  window.location.hash = ''
})

describe('customer app navigation', () => {
  it('defaults to the catalogue', async () => {
    const wrapper = await mountedAt('')
    expect(wrapper.find('[data-test="nav-catalog"]').attributes('aria-current')).toBe('page')
  })

  it('renders the orders screen at #/orders', async () => {
    const wrapper = await mountedAt('#/orders')
    expect(wrapper.text()).toContain('我的订单')
  })

  it('renders the welfare screen at #/welfare', async () => {
    const wrapper = await mountedAt('#/welfare')
    expect(wrapper.text()).toContain('优惠券')
  })

  it('falls back to the catalogue for an unknown hash rather than a blank page', async () => {
    const wrapper = await mountedAt('#/nonsense')
    expect(wrapper.find('[data-test="nav-catalog"]').attributes('aria-current')).toBe('page')
  })

  it('writes the hash when a tab is clicked', async () => {
    const wrapper = await mountedAt('')
    await wrapper.find('[data-test="nav-orders"]').trigger('click')
    expect(window.location.hash).toBe('#/orders')
  })
})

import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import App from './App.vue'
import { MerchantApi, type Product, type Review, type Shop, type ShopOrder } from './shared/api'

/**
 * The merchant shell.
 *
 * <p>What is pinned: the console opens by reading the merchant's shops, it
 * picks the only shop automatically, the chosen shop scopes every screen, and a
 * merchant with no shop is told so rather than shown an empty product table.
 */
class FakeApi extends MerchantApi {
  shops: Shop[] = [{ shopId: 7, name: '山间杂货', status: 'ACTIVE', role: 'OWNER' }]
  products: Product[] = []
  orders: ShopOrder[] = []
  reviews: Review[] = []
  failShops: Error | null = null

  override async myShops(): Promise<Shop[]> {
    if (this.failShops) {
      throw this.failShops
    }
    return this.shops
  }

  override async listProducts(): Promise<Product[]> {
    return this.products
  }

  override async listOrders(): Promise<ShopOrder[]> {
    return this.orders
  }

  override async listReviews(): Promise<Review[]> {
    return this.reviews
  }
}

async function mountedAt(hash: string, api = new FakeApi()) {
  window.location.hash = hash
  const wrapper = mount(App, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

afterEach(() => {
  window.location.hash = ''
})

describe('merchant app shell', () => {
  it('opens on the products screen', async () => {
    const { wrapper } = await mountedAt('')
    expect(wrapper.find('[data-test="nav-products"]').attributes('aria-current')).toBe('page')
  })

  it('picks the only shop without making the merchant choose', async () => {
    const { wrapper } = await mountedAt('')
    // The shop's name in the brand tag proves the read answered and was picked.
    expect(wrapper.text()).toContain('山间杂货')
    expect(wrapper.find('[data-test="shop-select"]').exists()).toBe(true)
  })

  it('tells a merchant with no shop rather than showing an empty shelf', async () => {
    const api = new FakeApi()
    api.shops = []
    const { wrapper } = await mountedAt('', api)
    expect(wrapper.find('[data-test="no-shops"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="no-products"]').exists()).toBe(false)
  })

  it('scopes the products screen to the hash shop', async () => {
    const { wrapper, api } = await mountedAt('#/products?shop=7')
    // The read was made; an empty answer is the empty state, not a loading one.
    expect(wrapper.find('[data-test="no-products"]').exists()).toBe(true)
    expect(api.shops.length).toBe(1)
  })

  it('renders the orders screen at #/orders', async () => {
    const { wrapper } = await mountedAt('#/orders?shop=7')
    expect(wrapper.find('[data-test="nav-orders"]').attributes('aria-current')).toBe('page')
    expect(wrapper.find('[data-test="no-orders"]').exists()).toBe(true)
  })

  it('shows the refusal when the shop read fails', async () => {
    const api = new FakeApi()
    api.failShops = new Error('只有商家可以查看自己的店铺')
    const { wrapper } = await mountedAt('', api)
    expect(wrapper.find('[data-test="error"]').text()).toContain('只有商家可以查看自己的店铺')
  })
})

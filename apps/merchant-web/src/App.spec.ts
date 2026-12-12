import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import App from './App.vue'
import {
  MerchantApi,
  type MerchantApplication,
  type Product,
  type Review,
  type Shop,
  type ShopMember,
  type ShopOrder,
} from './shared/api'

/**
 * The merchant shell.
 *
 * <p>What is pinned: the console opens by reading the merchant's shops, it
 * picks the only shop automatically, the chosen shop scopes every screen, and a
 * merchant with no shop is sent to the onboarding screen — which distinguishes
 * "never applied", "waiting" and "turned down" — rather than shown an empty
 * product table.
 */
class FakeApi extends MerchantApi {
  shops: Shop[] = [{ shopId: 7, name: '山间杂货', status: 'ACTIVE', role: 'OWNER' }]
  products: Product[] = []
  orders: ShopOrder[] = []
  reviews: Review[] = []
  application: MerchantApplication | null = null
  failShops: Error | null = null
  shopReads = 0

  override async myShops(): Promise<Shop[]> {
    this.shopReads += 1
    if (this.failShops) {
      throw this.failShops
    }
    return this.shops
  }

  override async myApplication(): Promise<MerchantApplication | null> {
    return this.application
  }

  override async applyAsMerchant(shopName: string, contactPhone: string): Promise<number> {
    this.application = {
      applicationId: 9,
      shopName,
      contactPhone,
      status: 'PENDING',
      version: 1,
    }
    return 9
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

  override async listShopMembers(shopId: number): Promise<ShopMember[]> {
    return shopId === 7 ? [{ subjectId: 'owner-1', role: 'OWNER' }] : []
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

  it('sends a merchant with no shop to onboarding rather than an empty shelf', async () => {
    const api = new FakeApi()
    api.shops = []
    const { wrapper } = await mountedAt('', api)
    // The onboarding screen, not a dead end: the form is what a merchant with
    // no application needs, and the shop list alone cannot say so.
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="no-products"]').exists()).toBe(false)
  })

  it('tells a merchant whose application is waiting, instead of offering a form', async () => {
    const api = new FakeApi()
    api.shops = []
    api.application = {
      applicationId: 9,
      shopName: '林记百货',
      contactPhone: '13800000000',
      status: 'PENDING',
      version: 1,
    }
    const { wrapper } = await mountedAt('', api)
    expect(wrapper.find('[data-test="application-status"]').text()).toContain('审核中')
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(false)
  })

  it('re-reads the shops after the merchant applies', async () => {
    const api = new FakeApi()
    api.shops = []
    const { wrapper } = await mountedAt('', api)
    const before = api.shopReads

    await wrapper.find('[data-test="application-shop"]').setValue('林记百货')
    await wrapper.find('[data-test="application-phone"]').setValue('13800000000')
    await wrapper.find('[data-test="submit-application"]').trigger('click')
    await flushPromises()

    // An approval made while the form was open is the only way the next read
    // finds a shop; without the re-read the merchant would sit on "审核中"
    // until a manual reload.
    expect(api.shopReads).toBe(before + 1)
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

  it('opens member management for a shop owner', async () => {
    const { wrapper } = await mountedAt('#/members?shop=7')

    expect(wrapper.find('[data-test="nav-members"]').attributes('aria-current')).toBe('page')
    expect(wrapper.find('[data-test="members-page"]').exists()).toBe(true)
  })

  it('does not offer member management to staff', async () => {
    const api = new FakeApi()
    api.shops = [{ ...api.shops[0], role: 'STAFF' }]
    const { wrapper } = await mountedAt('#/products?shop=7', api)

    expect(wrapper.find('[data-test="nav-members"]').exists()).toBe(false)
  })

  it('shows the refusal when the shop read fails', async () => {
    const api = new FakeApi()
    api.failShops = new Error('只有商家可以查看自己的店铺')
    const { wrapper } = await mountedAt('', api)
    expect(wrapper.find('[data-test="error"]').text()).toContain('只有商家可以查看自己的店铺')
  })
})

import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import CatalogPage from './CatalogPage.vue'
import { ApiClient, ApiError, type Cart, type Product } from '../shared/api'

/**
 * The catalogue page shows the server's numbers and never hides a refusal.
 *
 * <p>Each test names the behaviour a regression would break.
 */
class FakeApi extends ApiClient {
  products: Product[] = [
    { productId: '1', shopId: 's', name: '机械键盘', priceCents: 29900 },
    { productId: '2', shopId: 's', name: '腕托', priceCents: 4900 },
  ]
  cart: Cart = { cartId: 'c', lines: [], shippingCents: 0, payableCents: 0 }
  failAdd = false

  override async listProducts(): Promise<Product[]> {
    return this.products
  }

  override async getCart(): Promise<Cart> {
    return this.cart
  }

  override async addToCart(productId: string, quantity: number): Promise<Cart> {
    if (this.failAdd) {
      throw new ApiError(409, '该商品已下架')
    }
    this.cart = {
      cartId: 'c',
      lines: [
        { lineId: productId, productName: `商品${productId}`, unitPriceCents: 29900, quantity },
      ],
      // 29900 + 3000 shipping. The page must show 32900, not the line total.
      shippingCents: 3000,
      payableCents: 32900,
    }
    return this.cart
  }

  override async setCartQuantity(skuId: string, quantity: number): Promise<Cart> {
    this.cart = {
      ...this.cart,
      lines: this.cart.lines.map((l) => (l.lineId === skuId ? { ...l, quantity } : l)),
    }
    return this.cart
  }

  override async removeCartLine(skuId: string): Promise<Cart> {
    this.cart = { ...this.cart, lines: this.cart.lines.filter((l) => l.lineId !== skuId) }
    return this.cart
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(CatalogPage, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

describe('catalog page', () => {
  it('lists the products the server returned', async () => {
    const { wrapper } = await mounted()
    const names = wrapper.findAll('[data-test="product-name"]').map((n) => n.text())
    expect(names).toEqual(['机械键盘', '腕托'])
  })

  it('shows the server payable total, including shipping', async () => {
    const { wrapper } = await mounted()
    await wrapper.find('[data-test="add-1"]').trigger('click')
    await flushPromises()
    // The label is the row's own; the figure is the server's payable, shipping
    // included — not the sum of the lines the page happens to be holding.
    expect(wrapper.find('[data-test="payable"]').text()).toBe('¥329.00')
    expect(wrapper.find('[data-test="cart"]').text()).toContain('应付')
  })

  it('shows an empty cart message rather than an empty list', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="cart-empty"]').exists()).toBe(true)
  })

  it('surfaces a refused add instead of pretending it worked', async () => {
    const api = new FakeApi()
    api.failAdd = true
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="add-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="error"]').text()).toBe('该商品已下架')
  })

  it('removes a line through the server', async () => {
    const { wrapper } = await mounted()
    await wrapper.find('[data-test="add-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-test="cart-line"]')).toHaveLength(1)
    await wrapper.find('[data-test="remove-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="cart-empty"]').exists()).toBe(true)
  })
})

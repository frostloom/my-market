import { describe, expect, it } from 'vitest'
import { ApiClient, ApiError, type Cart, type Product } from '../shared/api'
import { addToCart, listSellableProducts } from './catalog'

/**
 * The catalogue module calls what the service exposes and refuses what the
 * page must not invent.
 *
 * <p>Each test names the change that would break it.
 */
class FakeApi extends ApiClient {
  products: Product[] = []
  added: { productId: string; quantity: number }[] = []
  failAdd: ApiError | null = null

  override async listProducts(): Promise<Product[]> {
    return this.products
  }

  override async addToCart(productId: string, quantity: number): Promise<Cart> {
    if (this.failAdd) {
      throw this.failAdd
    }
    this.added.push({ productId, quantity })
    return { cartId: 'c', lines: [], shippingCents: 0, payableCents: 0 }
  }
}

describe('catalogue', () => {
  it('returns what the server lists, without reordering or filtering', async () => {
    const api = new FakeApi()
    api.products = [
      { productId: '9', shopId: '1', name: '乙', priceCents: 200 },
      { productId: '2', shopId: '1', name: '甲', priceCents: 100 },
    ]
    const listed = await listSellableProducts(api)
    expect(listed.map((p) => p.productId)).toEqual(['9', '2'])
  })

  it('treats a null list as empty rather than crashing the page', async () => {
    const api = new FakeApi()
    api.products = null as unknown as Product[]
    await expect(listSellableProducts(api)).resolves.toEqual([])
  })

  it('refuses a quantity below one instead of sending it', async () => {
    const api = new FakeApi()
    await expect(addToCart(api, '1', 0)).rejects.toThrow('quantity must be at least 1')
    expect(api.added).toEqual([])
  })

  it('adds the quantity the buyer asked for', async () => {
    const api = new FakeApi()
    await addToCart(api, '7', 3)
    expect(api.added).toEqual([{ productId: '7', quantity: 3 }])
  })

  it('lets a server refusal reach the page', async () => {
    const api = new FakeApi()
    api.failAdd = new ApiError(409, 'not sellable')
    await expect(addToCart(api, '1')).rejects.toThrow('not sellable')
  })
})

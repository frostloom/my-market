import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ProductsPage from './ProductsPage.vue'
import { ApiError, MerchantApi, type Product } from '../shared/api'

/**
 * The product shelf.
 *
 * <p>What is pinned: the merchant's own commands are draft and submit, the
 * submit carries the version the row showed, and a refusal is shown rather
 * than turned into a success.
 */
class FakeApi extends MerchantApi {
  products: Product[] = [
    { productId: '11', shopId: '7', name: '手冲滤杯', priceCents: 12900, status: 'DRAFT', version: 2 },
    { productId: '12', shopId: '7', name: '分享壶', priceCents: 24900, status: 'PUBLISHED', version: 5 },
  ]
  submitted: { productId: string; version: number }[] = []
  created: { shopId: number; name: string; priceCents: number }[] = []
  failSubmit: ApiError | null = null

  override async listProducts(shopId: number): Promise<Product[]> {
    return this.products.filter((p) => p.shopId === String(shopId))
  }

  override async createProductDraft(shopId: number, name: string, priceCents: number) {
    this.created.push({ shopId, name, priceCents })
    const draft: Product = {
      productId: String(100 + this.created.length),
      shopId: String(shopId),
      name,
      priceCents,
      status: 'DRAFT',
      version: 1,
    }
    this.products = [...this.products, draft]
    return draft
  }

  override async submitProduct(productId: string, expectedVersion: number) {
    if (this.failSubmit) {
      throw this.failSubmit
    }
    this.submitted.push({ productId, version: expectedVersion })
    this.products = this.products.map((p) =>
      p.productId === productId ? { ...p, status: 'PENDING_REVIEW', version: p.version + 1 } : p,
    )
    return this.products.find((p) => p.productId === productId)!
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(ProductsPage, { props: { api, shopId: 7 } })
  await flushPromises()
  return { wrapper, api }
}

describe('merchant products page', () => {
  it('lists the shop products with their status', async () => {
    const { wrapper } = await mounted()
    const names = wrapper.findAll('[data-test="product-row-name"]').map((n) => n.text())
    expect(names).toEqual(['手冲滤杯', '分享壶'])
    expect(wrapper.find('[data-test="product-11"]').text()).toContain('草稿')
    expect(wrapper.find('[data-test="product-12"]').text()).toContain('已上架')
  })

  it('drafts a product in yuan and crosses the wire in fen', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="product-name"]').setValue('滤纸')
    await wrapper.find('[data-test="product-price"]').setValue('29.9')
    await wrapper.find('[data-test="create-product"]').trigger('click')
    await flushPromises()

    expect(api.created).toEqual([{ shopId: 7, name: '滤纸', priceCents: 2990 }])
  })

  it('submits at the version the row showed', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="submit-11"]').trigger('click')
    await flushPromises()

    expect(api.submitted).toEqual([{ productId: '11', version: 2 }])
    expect(wrapper.find('[data-test="product-11"]').text()).toContain('待审核')
  })

  it('does not offer a submit for a product already under review or published', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="submit-12"]').exists()).toBe(false)
  })

  it('shows the server refusal instead of a success', async () => {
    const api = new FakeApi()
    api.failSubmit = new ApiError(409, '商品已被其他操作更新')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="submit-11"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toContain('商品已被其他操作更新')
    expect(api.submitted).toEqual([])
  })

  it('refuses a draft with no name without calling the server', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="create-product"]').trigger('click')
    await flushPromises()

    expect(api.created).toEqual([])
    expect(wrapper.find('[data-test="error"]').text()).toContain('商品名称')
  })
})

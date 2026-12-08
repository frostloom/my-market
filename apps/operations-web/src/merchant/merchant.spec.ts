import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import MerchantConsole from './MerchantConsole.vue'
import { ApiError, OperationsApi, type Product, type ReviewDecision } from '../shared/api'

/**
 * The merchant console drives only the endpoints the edge service has.
 *
 * <p>Each test names the behaviour a regression would break. The fake echoes
 * versions the way the service does, so a screen that stops sending the version
 * it read fails here rather than in production.
 */
class FakeOps extends OperationsApi {
  nextId = 1
  products: Record<string, Product> = {}
  reviews: { productId: string; decision: ReviewDecision; expectedVersion: number }[] = []
  calls: { path: string; body: unknown }[] = []
  failReview: ApiError | null = null

  override async applyAsMerchant(shopName: string, contactPhone: string): Promise<number> {
    this.calls.push({ path: '/api/merchants/applications', body: { shopName, contactPhone } })
    return 9
  }

  override async createProductDraft(shopId: string, name: string, priceCents: number): Promise<Product> {
    this.calls.push({ path: '/api/products', body: { shopId, name, priceCents } })
    const id = String(this.nextId++)
    const product: Product = {
      productId: id,
      shopId,
      name,
      priceCents,
      status: 'DRAFT',
      version: 1,
    }
    this.products[id] = product
    return product
  }

  override async submitProduct(productId: string, expectedVersion: number): Promise<Product> {
    this.calls.push({ path: `/api/products/${productId}/submit`, body: { expectedVersion } })
    const next = { ...this.products[productId], status: 'PENDING_REVIEW' as const, version: expectedVersion + 1 }
    this.products[productId] = next
    return next
  }

  override async reviewProduct(
    productId: string,
    decision: ReviewDecision,
    expectedVersion: number,
  ): Promise<Product> {
    this.reviews.push({ productId, decision, expectedVersion })
    if (this.failReview) {
      throw this.failReview
    }
    const status = decision === 'APPROVE' ? ('PUBLISHED' as const) : ('DRAFT' as const)
    const next = { ...this.products[productId], status, version: expectedVersion + 1 }
    this.products[productId] = next
    return next
  }
}

async function mounted(api = new FakeOps()) {
  const wrapper = mount(MerchantConsole, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

async function draftProduct(wrapper: Awaited<ReturnType<typeof mounted>>['wrapper']) {
  await wrapper.find('[data-test="shop-id"]').setValue('7')
  await wrapper.find('[data-test="product-name"]').setValue('机械键盘')
  await wrapper.find('[data-test="product-price"]').setValue('299')
  await wrapper.find('[data-test="create-product"]').trigger('click')
  await flushPromises()
}

describe('merchant console', () => {
  it('submits an application and shows the id the server returned', async () => {
    const { wrapper } = await mounted()
    await wrapper.find('[data-test="shop-name"]').setValue('小店')
    await wrapper.find('[data-test="contact-phone"]').setValue('13800000000')
    await wrapper.find('[data-test="apply"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="notice"]').text()).toContain('9')
  })

  it('offers no approval button, because the edge has no approval route', async () => {
    const { wrapper } = await mounted()
    await wrapper.find('[data-test="shop-name"]').setValue('小店')
    await wrapper.find('[data-test="apply"]').trigger('click')
    await flushPromises()
    // A button here could only ever 404; the console must not offer it.
    expect(wrapper.find('[data-test="approve"]').exists()).toBe(false)
  })

  it('converts a yuan price to integer fen on the wire', async () => {
    const { wrapper, api } = await mounted()
    await draftProduct(wrapper)
    const created = api.calls.find((c) => c.path === '/api/products')
    expect(created?.body).toEqual({ shopId: '7', name: '机械键盘', priceCents: 29900 })
  })

  it('does not offer a draft before a shop id is known', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="create-product"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="shop-required"]').exists()).toBe(true)
  })

  it('sends the version the screen read when submitting', async () => {
    const { wrapper, api } = await mounted()
    await draftProduct(wrapper)
    await wrapper.find('[data-test="submit-product"]').trigger('click')
    await flushPromises()
    const submitted = api.calls.find((c) => c.path.endsWith('/submit'))
    expect(submitted?.body).toEqual({ expectedVersion: 1 })
  })

  it('offers both approve and reject once a product is under review', async () => {
    const { wrapper } = await mounted()
    await draftProduct(wrapper)
    await wrapper.find('[data-test="submit-product"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="approve-product"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="reject-product"]').exists()).toBe(true)
  })

  it('sends REJECT as a rejection, not an approval', async () => {
    const { wrapper, api } = await mounted()
    await draftProduct(wrapper)
    await wrapper.find('[data-test="submit-product"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-test="reject-product"]').trigger('click')
    await flushPromises()
    expect(api.reviews[0].decision).toBe('REJECT')
    expect(wrapper.find('[data-test="product-status"]').text()).toContain('DRAFT')
  })

  it('shows a refusal instead of claiming the product was published', async () => {
    const { wrapper, api } = await mounted()
    await draftProduct(wrapper)
    await wrapper.find('[data-test="submit-product"]').trigger('click')
    await flushPromises()
    api.failReview = new ApiError(403, '只有平台运营可以审核商品')
    await wrapper.find('[data-test="approve-product"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="error"]').text()).toBe('只有平台运营可以审核商品')
    expect(wrapper.find('[data-test="product-status"]').text()).toContain('PENDING_REVIEW')
  })
})

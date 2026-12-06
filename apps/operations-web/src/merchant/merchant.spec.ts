import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import MerchantConsole from './MerchantConsole.vue'
import { ApiError, OperationsApi, type MerchantApplication, type Product } from '../shared/api'

/**
 * The operations vertical: apply → platform approve → product draft → submit →
 * publish.
 *
 * <p>The fake implements the wire contract: it issues ids, echoes versions, and
 * refuses a stale version the way the service does. A component that stops
 * sending the version it read, or that treats a refusal as success, fails here.
 */
class FakeOps extends OperationsApi {
  application: MerchantApplication | null = null
  approved: string[] = []
  products: Record<string, Product> = {}
  calls: { path: string; body: unknown }[] = []
  private nextProduct = 1

  override async applyAsMerchant(shopName: string, contactPhone: string): Promise<MerchantApplication> {
    this.calls.push({ path: '/api/merchants/applications', body: { shopName, contactPhone } })
    this.application = {
      applicationId: 'app-1',
      shopName,
      contactPhone,
      status: 'PENDING',
      // The row had already been edited twice, so the version a screen reads is
      // not always 1; a screen that sends a hardcoded 1 must lose.
      version: 3,
    }
    return this.application
  }

  override async approveApplication(applicationId: string, expectedVersion: number) {
    this.calls.push({
      path: `/api/merchants/applications/${applicationId}/approve`,
      body: { expectedVersion },
    })
    if (!this.application || this.application.version !== expectedVersion) {
      throw new ApiError(409, '申请已被处理')
    }
    this.application = { ...this.application, status: 'APPROVED', version: expectedVersion + 1 }
    this.approved.push(applicationId)
    return { merchantId: 'merchant-1', shopId: 'shop-1' }
  }

  override async createProductDraft(shopId: string, name: string, priceCents: number): Promise<Product> {
    this.calls.push({ path: '/api/products', body: { shopId, name, priceCents } })
    const product: Product = {
      productId: `product-${this.nextProduct++}`,
      shopId,
      name,
      priceCents,
      status: 'DRAFT',
      version: 1,
    }
    this.products[product.productId] = product
    return product
  }

  override async submitProduct(productId: string, expectedVersion: number): Promise<Product> {
    this.calls.push({ path: `/api/products/${productId}/submit`, body: { expectedVersion } })
    const product = this.products[productId]
    if (!product || product.version !== expectedVersion) {
      throw new ApiError(409, '商品版本已变化')
    }
    const submitted = { ...product, status: 'PENDING_REVIEW' as const, version: expectedVersion + 1 }
    this.products[productId] = submitted
    return submitted
  }

  override async publishProduct(productId: string, expectedVersion: number): Promise<Product> {
    this.calls.push({ path: `/api/products/${productId}/review`, body: { decision: 'APPROVE', expectedVersion } })
    const product = this.products[productId]
    if (!product || product.version !== expectedVersion) {
      throw new ApiError(409, '商品版本已变化')
    }
    const published = { ...product, status: 'PUBLISHED' as const, version: expectedVersion + 1 }
    this.products[productId] = published
    return published
  }
}

describe('merchant console', () => {
  /**
   * The bound vertical case: apply, approve, draft, submit, publish.
   *
   * <p>Fails if any step skips its server call, if the version the screen read
   * is not the version it sends, or if the final status is not the server's.
   */
  it('merchantApplicationBecomesAPublishedProduct', async () => {
    const api = new FakeOps()
    const wrapper = mount(MerchantConsole, { props: { api } })

    await wrapper.get('[data-test="shop-name"]').setValue('冰蓝咖啡')
    await wrapper.get('[data-test="contact-phone"]').setValue('13800000000')
    await wrapper.get('[data-test="apply"]').trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-test="application"]').text()).toContain('PENDING')

    await wrapper.get('[data-test="approve"]').trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-test="application"]').text()).toContain('APPROVED')

    await wrapper.get('[data-test="product-name"]').setValue('冷萃咖啡豆')
    // 0.29 yuan is the float trap: 0.29 * 100 is 28.999999999999996, so a
    // client that forgets to round sends 28.999999999999996 fen.
    await wrapper.get('[data-test="product-price"]').setValue('0.29')
    await wrapper.get('[data-test="create-product"]').trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-test="product"]').text()).toContain('DRAFT')

    await wrapper.get('[data-test="submit-product"]').trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-test="product"]').text()).toContain('PENDING_REVIEW')

    await wrapper.get('[data-test="publish-product"]').trigger('click')
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-test="product"]').text()).toContain('PUBLISHED')

    // The price crossed the wire as integer fen, never as a float.
    expect(api.calls).toContainEqual({
      path: '/api/products',
      body: { shopId: 'shop-1', name: '冷萃咖啡豆', priceCents: 29 },
    })
  })

  /**
   * Fails if a stale approval is shown as success. The server refuses it and
   * the screen shows the server's message.
   */
  it('aStaleApprovalShowsTheServersRefusal', async () => {
    const api = new FakeOps()
    const wrapper = mount(MerchantConsole, { props: { api } })
    await wrapper.get('[data-test="shop-name"]').setValue('冰蓝咖啡')
    await wrapper.get('[data-test="contact-phone"]').setValue('13800000000')
    await wrapper.get('[data-test="apply"]').trigger('click')
    await wrapper.vm.$nextTick()

    // Another operator approved it first, at the version the application had.
    await api.approveApplication('app-1', 3)
    await wrapper.get('[data-test="approve"]').trigger('click')
    await wrapper.vm.$nextTick()

    expect(wrapper.get('[data-test="error"]').text()).toContain('申请已被处理')
  })

  /**
   * Fails if a product draft can be created before the shop exists. The shop id
   * comes from the approval, not from a field the user typed.
   */
  it('aProductNeedsAnApprovedShop', async () => {
    const api = new FakeOps()
    const wrapper = mount(MerchantConsole, { props: { api } })

    expect(wrapper.find('[data-test="create-product"]').exists()).toBe(false)
    expect(api.calls.filter((call) => call.path === '/api/products')).toEqual([])
  })
})

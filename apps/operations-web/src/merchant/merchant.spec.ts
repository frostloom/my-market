import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import MerchantConsole from './MerchantConsole.vue'
import {
  ApiError,
  OperationsApi,
  type ApprovedMerchant,
  type MerchantApplication,
  type Product,
  type ReviewDecision,
} from '../shared/api'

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
  queue: MerchantApplication[] = []
  failQueue: ApiError | null = null
  approvals: { applicationId: string; expectedVersion: number }[] = []

  override async listApplications(): Promise<MerchantApplication[]> {
    if (this.failQueue) {
      throw this.failQueue
    }
    return this.queue
  }

  override async approveApplication(
    applicationId: string,
    expectedVersion: number,
  ): Promise<ApprovedMerchant> {
    this.approvals.push({ applicationId, expectedVersion })
    this.queue = this.queue.filter((a) => a.applicationId !== applicationId)
    return { applicationId, merchantId: '5', shopId: '7' }
  }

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

  listed: string[] = []
  failList: ApiError | null = null

  override async listProducts(shopId: string): Promise<Product[]> {
    this.listed.push(shopId)
    if (this.failList) {
      throw this.failList
    }
    return Object.values(this.products).filter((p) => p.shopId === shopId)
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

  it('lists the waiting applications and approves at the version it showed', async () => {
    const api = new FakeOps()
    api.queue = [
      { applicationId: '3', shopName: '小店', contactPhone: '13800000000', status: 'PENDING', version: 4 },
    ]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="application-shop"]').text()).toBe('小店')

    await wrapper.find('[data-test="approve-3"]').trigger('click')
    await flushPromises()

    expect(api.approvals).toEqual([{ applicationId: '3', expectedVersion: 4 }])
    expect(wrapper.find('[data-test="application"]').exists()).toBe(false)
  })

  it('fills the minted shop id in, so the draft targets a shop that exists', async () => {
    const api = new FakeOps()
    api.queue = [
      { applicationId: '3', shopName: '小店', contactPhone: '13800000000', status: 'PENDING', version: 1 },
    ]
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="approve-3"]').trigger('click')
    await flushPromises()

    expect((wrapper.find('[data-test="shop-id"]').element as HTMLInputElement).value).toBe('7')
    expect(wrapper.find('[data-test="create-product"]').exists()).toBe(true)
  })

  it('does not claim the queue is empty before it has answered', async () => {
    const api = new FakeOps()
    let release: (value: MerchantApplication[]) => void = () => {}
    api.listApplications = () => new Promise((resolve) => { release = resolve })

    const wrapper = mount(MerchantConsole, { props: { api } })
    // The read is still in flight: "nothing waiting" would be a claim the page
    // has no evidence for.
    expect(wrapper.find('[data-test="no-applications"]').exists()).toBe(false)

    release([])
    await flushPromises()
    expect(wrapper.find('[data-test="no-applications"]').exists()).toBe(true)
  })

  it('shows a refused queue as an error, not as an empty queue', async () => {
    const api = new FakeOps()
    api.failQueue = new ApiError(403, '只有平台运营可以查看申请')
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="error"]').text()).toBe('只有平台运营可以查看申请')
    // A refused read is not "nothing is waiting": the empty state would tell an
    // operator without the role that the queue is clear. The browser suite
    // caught this — the 403 and 暂无待审核申请 rendered side by side.
    expect(wrapper.find('[data-test="no-applications"]').exists()).toBe(false)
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
    expect(wrapper.find('[data-test="product-status"]').text()).toContain('草稿')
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
    expect(wrapper.find('[data-test="product-status"]').text()).toContain('待审核')
  })

  it('lists the shop’s products after a draft, so a reload does not lose it', async () => {
    const api = new FakeOps()
    api.products = {
      '3': { productId: '3', shopId: '7', name: '机械键盘', priceCents: 29900, status: 'DRAFT', version: 1 },
    }
    const { wrapper } = await mounted(api)

    await wrapper.find('[data-test="shop-id"]').setValue('7')
    await wrapper.find('[data-test="refresh-products"]').trigger('click')
    await flushPromises()

    expect(api.listed).toEqual(['7'])
    expect(wrapper.find('[data-test="product-row-3"]').text()).toContain('机械键盘')
    expect(wrapper.find('[data-test="product-row-3"]').text()).toContain('299.00')
  })

  it('shows a refused listing as an error, not as an empty shop', async () => {
    const api = new FakeOps()
    api.failList = new ApiError(403, '不是该店铺成员')
    const { wrapper } = await mounted(api)

    await wrapper.find('[data-test="shop-id"]').setValue('7')
    await wrapper.find('[data-test="refresh-products"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toBe('不是该店铺成员')
    expect(wrapper.find('[data-test="no-products"]').exists()).toBe(false)
  })

  it('does not claim the shop has no products before the read answers', async () => {
    const api = new FakeOps()
    let release: (rows: Product[]) => void = () => {}
    api.listProducts = () => new Promise((resolve) => { release = resolve })
    const { wrapper } = await mounted(api)

    await wrapper.find('[data-test="shop-id"]').setValue('7')
    await wrapper.find('[data-test="refresh-products"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="no-products"]').exists()).toBe(false)

    release([])
    await flushPromises()
    expect(wrapper.find('[data-test="no-products"]').exists()).toBe(true)
  })

  it('selects a listed product so its next command names the version the list showed', async () => {
    const api = new FakeOps()
    api.products = {
      '3': { productId: '3', shopId: '7', name: '机械键盘', priceCents: 29900, status: 'DRAFT', version: 4 },
    }
    const { wrapper } = await mounted(api)

    await wrapper.find('[data-test="shop-id"]').setValue('7')
    await wrapper.find('[data-test="refresh-products"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-test="product-row-3"] button').trigger('click')
    await flushPromises()
    await wrapper.find('[data-test="submit-product"]').trigger('click')
    await flushPromises()

    expect(api.calls.find((c) => c.path === '/api/products/3/submit')?.body).toEqual({
      expectedVersion: 4,
    })
  })
})

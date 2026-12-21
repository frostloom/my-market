import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import ProductPage from './ProductPage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: {
    catalogDetail: vi.fn(),
    favorites: vi.fn(),
    shopReviews: vi.fn(),
    addToCart: vi.fn(),
  },
}))


describe('product page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(api.catalogDetail).mockResolvedValue({
      productId: 1,
      skuId: 1,
      shopId: 2,
      merchantId: 20,
      shopName: '山序器物',
      name: '蘑菇桌灯',
      spec: '燕麦白',
      aiProduct: false,
      entitlementKind: 'NONE',
      entitlementPlanRef: '',
      priceCents: 19900,
      priceVersion: 1,
      availableStock: 5,
      productVersion: 1,
      images: ['/assets/design-v2/lamp-1.png', '/assets/design-v2/lamp-2.png'],
      attributes: { 材质: '磨砂玻璃', 尺寸: '直径 30cm' },
    } as never)
    vi.mocked(api.favorites).mockResolvedValue([] as never)
    vi.mocked(api.shopReviews).mockResolvedValue([] as never)
  })

  it('shows product images, switches the active image and lists attributes', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/products/:productId', component: ProductPage }],
    })
    await router.push('/products/1')
    await router.isReady()
    const wrapper = mount(ProductPage, { global: { plugins: [router] } })
    await flushPromises()

    const main = wrapper.find('.gallery-main')
    expect(main.attributes('src')).toBe('/assets/design-v2/lamp-1.png')
    expect(wrapper.findAll('.gallery-thumb')).toHaveLength(2)
    await wrapper.findAll('.gallery-thumb')[1].trigger('click')
    expect(wrapper.find('.gallery-main').attributes('src')).toBe('/assets/design-v2/lamp-2.png')
    expect(wrapper.text()).toContain('材质')
    expect(wrapper.text()).toContain('磨砂玻璃')
    expect(wrapper.text()).toContain('尺寸')
    expect(wrapper.text()).toContain('直径 30cm')
  })
})

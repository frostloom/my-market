import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import HomePage from './HomePage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: {
    contentColumns: vi.fn(async () => [
      {
        columnId: 1,
        name: '首页精选',
        slug: 'home-featured',
        description: '每日推荐',
        products: [
          {
            productId: 1,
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
            productVersion: 1,
          },
        ],
      },
    ]),
    catalog: vi.fn(async () => [
      {
        productId: 1,
        skuId: 1,
        shopId: 2,
        shopName: '山序器物',
        name: '蘑菇桌灯',
        spec: '燕麦白',
        category: '家居',
        aiProduct: false,
        entitlementKind: 'NONE',
        entitlementPlanRef: '',
        priceCents: 19900,
        priceVersion: 1,
        availableStock: 5,
        productVersion: 1,
      },
    ]),
  },
  telemetry: { record: vi.fn(), setConsent: vi.fn(), hasConsent: () => true },
  oidc: { isAuthenticated: () => true, logout: () => '/', getAccessToken: () => 'tok' },
}))

describe('customer home page', () => {
  it('renders published products and money', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: HomePage }] })
    await router.push('/')
    await router.isReady()
    const wrapper = mount(HomePage, { global: { plugins: [router] } })
    await flushPromises()
    expect(wrapper.text()).toContain('蘑菇桌灯')
    expect(wrapper.text()).toContain('家居')
    expect(wrapper.text()).toContain('¥199.00')
    expect(wrapper.find('.banner').exists()).toBe(true)
    expect(wrapper.text()).toContain('首页精选')

    await wrapper.find('input[aria-label="商品品类"]').setValue('数码')
    await flushPromises()
    expect(vi.mocked(api.catalog)).toHaveBeenLastCalledWith(expect.objectContaining({
      category: '数码',
      sort: 'default',
    }))
  })
})

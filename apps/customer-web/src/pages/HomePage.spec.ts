import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import HomePage from './HomePage.vue'

vi.mock('../api', () => ({
  api: {
    catalog: vi.fn(async () => [
      {
        productId: 1,
        skuId: 1,
        shopId: 2,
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
      },
    ]),
  },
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
    expect(wrapper.text()).toContain('¥199.00')
    expect(wrapper.find('.banner').exists()).toBe(true)
  })
})

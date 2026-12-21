import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import AfterSaleDetailPage from './AfterSaleDetailPage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: { afterSale: vi.fn() },
}))

describe('after-sale detail page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('renders request details and completed progress for a succeeded refund', async () => {
    vi.mocked(api.afterSale).mockResolvedValue({
      requestId: 11,
      lineId: 3,
      shopId: 2,
      productName: '蘑菇桌灯',
      quantity: 1,
      refundCents: 1990,
      reason: '不需要了',
      status: 'SUCCEEDED',
      version: 3,
      createdAt: '2026-12-01T00:00:00Z',
    } as never)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/after-sales/:requestId', component: AfterSaleDetailPage },
        { path: '/after-sales', component: { template: '<div />' } },
      ],
    })
    await router.push('/after-sales/11')
    await router.isReady()
    const wrapper = mount(AfterSaleDetailPage, { global: { plugins: [router] } })
    await flushPromises()
    expect(api.afterSale).toHaveBeenCalledWith(11)
    expect(wrapper.text()).toContain('蘑菇桌灯')
    expect(wrapper.text()).toContain('¥19.90')
    expect(wrapper.text()).toContain('退款完成')
    expect(wrapper.findAll('.timeline .done')).toHaveLength(3)
    wrapper.unmount()
  })

  it('explains a rejected request without marking refund steps complete', async () => {
    vi.mocked(api.afterSale).mockResolvedValue({
      requestId: 12,
      lineId: 3,
      shopId: 2,
      refundCents: 1990,
      reason: '不合适',
      status: 'REJECTED',
      version: 2,
      createdAt: '2026-12-01T00:00:00Z',
    } as never)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/after-sales/:requestId', component: AfterSaleDetailPage },
        { path: '/after-sales', component: { template: '<div />' } },
      ],
    })
    await router.push('/after-sales/12')
    await router.isReady()
    const wrapper = mount(AfterSaleDetailPage, { global: { plugins: [router] } })
    await flushPromises()
    expect(wrapper.text()).toContain('本次售后申请已被拒绝，退款未执行')
    expect(wrapper.findAll('.timeline .done')).toHaveLength(1)
    wrapper.unmount()
  })
})

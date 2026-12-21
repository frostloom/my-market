import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import CheckoutPage from './CheckoutPage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: {
    cart: vi.fn(),
    coupons: vi.fn(),
    addresses: vi.fn(),
    workspaces: vi.fn(),
    checkoutPreview: vi.fn(),
    checkoutConfirm: vi.fn(),
  },
}))

describe('checkout page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(api.cart).mockResolvedValue({
      cartVersion: 3,
      lines: [{ lineId: 1, productName: '蘑菇桌灯', quantity: 1, unitPriceCents: 1990 }],
    } as never)
    vi.mocked(api.coupons).mockResolvedValue({ coupons: [], offers: [] } as never)
    vi.mocked(api.addresses).mockResolvedValue([
      { addressId: 1, recipient: '李四', phone: '13900000000', province: '上海市', city: '上海市', district: '浦东新区', detail: '世纪大道 2 号', label: '公司', isDefault: false },
      { addressId: 2, recipient: '张三', phone: '13800000000', province: '浙江省', city: '杭州市', district: '西湖区', detail: '文三路 1 号', label: '家', isDefault: true },
    ] as never)
    vi.mocked(api.workspaces).mockResolvedValue([] as never)
    vi.mocked(api.checkoutPreview).mockResolvedValue({
      previewId: 7,
      hash: 'preview-hash',
      payableCents: 1990,
      discountCents: 0,
      expiresAt: '2026-12-18T10:00:00Z',
      shippingAddress: { addressId: 2, recipient: '张三', phone: '13800000000', province: '浙江省', city: '杭州市', district: '西湖区', detail: '文三路 1 号' },
    } as never)
    vi.mocked(api.checkoutConfirm).mockResolvedValue({ orderId: 9 } as never)
  })

  it('preselects the workspace named in the checkout query', async () => {
    vi.mocked(api.workspaces).mockResolvedValue([{ workspace_id: 5, name: '团队空间' }] as never)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/checkout', component: CheckoutPage },
        { path: '/orders/:id', component: { template: '<div />' } },
      ],
    })
    await router.push('/checkout?workspaceId=5')
    await router.isReady()
    const wrapper = mount(CheckoutPage, { global: { plugins: [router] } })
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text() === '生成预览')!.trigger('click')
    await flushPromises()
    expect(api.checkoutPreview).toHaveBeenCalledWith(expect.objectContaining({ beneficiaryWorkspaceId: 5 }))
    wrapper.unmount()
  })

  it('previews with the default address and confirms to the order page', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/checkout', component: CheckoutPage },
        { path: '/orders/:id', component: { template: '<div />' } },
        { path: '/account', component: { template: '<div />' } },
      ],
    })
    await router.push('/checkout')
    await router.isReady()
    const wrapper = mount(CheckoutPage, { global: { plugins: [router] } })
    await flushPromises()
    expect(wrapper.text()).toContain('张三')
    await wrapper.findAll('button').find((button) => button.text() === '生成预览')!.trigger('click')
    await flushPromises()
    expect(api.checkoutPreview).toHaveBeenCalledWith(expect.objectContaining({ cartVersion: 3, addressId: 2 }))
    expect(wrapper.text()).toContain('文三路 1 号')
    await wrapper.findAll('button').find((button) => button.text() === '确认下单')!.trigger('click')
    await flushPromises()
    expect(api.checkoutConfirm).toHaveBeenCalledWith(expect.objectContaining({ previewId: 7, previewHash: 'preview-hash' }))
    expect(router.currentRoute.value.path).toBe('/orders/9')
  })
})

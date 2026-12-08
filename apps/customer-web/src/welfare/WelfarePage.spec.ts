import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import WelfarePage from './WelfarePage.vue'
import { ApiClient, ApiError } from '../shared/api'
import type { Coupon } from './welfare'

class FakeApi extends ApiClient {
  coupons: Coupon[] = []
  failClaim: ApiError | null = null
  claimed: number[] = []

  override async get<T>(path: string): Promise<T> {
    if (path === '/api/me/coupons') {
      return { coupons: this.coupons } as unknown as T
    }
    throw new Error(`unexpected GET ${path}`)
  }

  override async post<T>(path: string): Promise<T> {
    if (this.failClaim) {
      throw this.failClaim
    }
    const id = Number(path.split('/')[4])
    this.claimed.push(id)
    this.coupons = this.coupons.map((c) =>
      c.couponId === id ? { ...c, status: 'REDEEMED' as const } : c,
    )
    return undefined as T
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(WelfarePage, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

describe('welfare page', () => {
  it('offers a claim only on an available coupon', async () => {
    const api = new FakeApi()
    api.coupons = [
      { couponId: 1, status: 'AVAILABLE', title: '满100减10' },
      { couponId: 2, status: 'REDEEMED', title: '满50减5' },
    ]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="claim-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="claim-2"]').exists()).toBe(false)
  })

  it('claims through the server and re-reads the list', async () => {
    const api = new FakeApi()
    api.coupons = [{ couponId: 1, status: 'AVAILABLE', title: '满100减10' }]
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="claim-1"]').trigger('click')
    await flushPromises()
    expect(api.claimed).toEqual([1])
    expect(wrapper.find('[data-test="coupon-status"]').text()).toBe('已使用')
  })

  it('shows a refusal instead of claiming success', async () => {
    const api = new FakeApi()
    api.coupons = [{ couponId: 1, status: 'AVAILABLE', title: '满100减10' }]
    api.failClaim = new ApiError(409, '已领完')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="claim-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="error"]').text()).toBe('已领完')
    expect(wrapper.find('[data-test="notice"]').exists()).toBe(false)
  })

  it('shows an empty state', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="no-coupons"]').exists()).toBe(true)
  })
})

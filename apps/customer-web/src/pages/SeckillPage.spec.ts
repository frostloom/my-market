import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import SeckillPage from './SeckillPage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: {
    seckillActivities: vi.fn(),
    buySeckill: vi.fn(),
    seckillReservation: vi.fn(),
    seckillVoucher: vi.fn(),
  },
}))

describe('seckill page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    vi.mocked(api.seckillActivities).mockResolvedValue([
      {
        id: 7,
        goods: { name: '蘑菇桌灯', spec: '燕麦白' },
        seckill_price_cent: 990,
        remain: 3,
      },
    ] as never)
    vi.mocked(api.buySeckill).mockResolvedValue({ voucher: 'M20261221120000000001', status: 'queued' } as never)
    vi.mocked(api.seckillReservation)
      .mockResolvedValueOnce({
        voucher: 'M20261221120000000001',
        status: 'queued',
      } as never)
      .mockResolvedValue({
        voucher: 'M20261221120000000001',
        status: 'paid',
        order_no: 'M20261221120000000001',
      } as never)
  })

  it('buys an activity and displays reservation status after refresh', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/seckill', component: SeckillPage },
        { path: '/orders', component: { template: '<div />' } },
      ],
    })
    await router.push('/seckill')
    await router.isReady()
    const wrapper = mount(SeckillPage, { global: { plugins: [router] } })
    await flushPromises()
    expect(wrapper.text()).toContain('蘑菇桌灯')
    await wrapper.findAll('button').find((button) => button.text() === '立即抢购')!.trigger('click')
    await flushPromises()
    expect(api.buySeckill).toHaveBeenCalledWith(7)
    expect(api.seckillReservation).toHaveBeenCalledWith(7)
    expect(wrapper.text()).toContain('排队中')
    expect(wrapper.text()).toContain('凭证：M20261221120000000001')
    expect(localStorage.getItem('my-market.seckill.vouchers')).toContain('M20261221120000000001')
    await wrapper.findAll('button').find((button) => button.text() === '刷新结果')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('已支付')
    expect(wrapper.text()).toContain('订单号：M20261221120000000001')
    wrapper.unmount()
  })
})

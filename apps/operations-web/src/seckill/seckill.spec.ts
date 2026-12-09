import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import SeckillCampaigns from './SeckillCampaigns.vue'
import { OperationsApi, ApiError } from '../shared/api'
import {
  closeCampaign,
  listCampaigns,
  listPoison,
  listReservations,
  type Campaign,
  type PoisonMessage,
  type Reservation,
} from './seckill'

/**
 * The platform's seckill campaign view.
 *
 * <p>What is pinned: the reconciliation is shown rather than one number to
 * trust, the activity filter is passed through, a close names the activity the
 * operator believes the allocation serves, and a refusal is shown rather than
 * swallowed. An unreachable campaign list is not "no campaigns".
 */

function campaign(overrides: Partial<Campaign> = {}): Campaign {
  return {
    allocationId: 1,
    skuId: 5,
    activityId: 9101,
    campaignRef: 'campaign-1',
    quantity: 10,
    held: 2,
    returned: 1,
    sellable: 7,
    reservationCount: 2,
    releasedCount: 1,
    ...overrides,
  }
}

function reservation(overrides: Partial<Reservation> = {}): Reservation {
  return {
    orderId: 11,
    reservationId: 'R1',
    allocationId: 1,
    activityId: 9101,
    skuId: 5,
    quantity: 1,
    seckillPriceCents: 1990,
    ordinaryPriceCents: 2990,
    released: false,
    acceptedAt: '2026-12-09T09:00:00Z',
    releasedAt: null,
    ...overrides,
  }
}

function poison(overrides: Partial<PoisonMessage> = {}): PoisonMessage {
  return {
    id: 3,
    topic: 'mall_seckill_orders_v2',
    messageId: 'msg-1',
    eventId: 'R9',
    payloadSha: 'abc',
    payloadLen: 42,
    reason: 'allocation was never issued',
    createdAt: '2026-12-09T09:30:00Z',
    ...overrides,
  }
}

function stubFetch(body: unknown = [], status = 200) {
  const calls: { url: string; init?: RequestInit }[] = []
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return Promise.resolve(
      new Response(JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('the seckill client matches SeckillOperationsController', () => {
  it('reads the campaigns without a filter by default', async () => {
    const calls = stubFetch([])
    await listCampaigns(new OperationsApi('http://api.test'))
    expect(calls[0].url).toBe('http://api.test/api/seckill/campaigns')
  })

  it('passes the activity filter through', async () => {
    const calls = stubFetch([])
    await listCampaigns(new OperationsApi('http://api.test'), 9101)
    expect(calls[0].url).toBe('http://api.test/api/seckill/campaigns?activityId=9101')
  })

  it('reads one allocation’s reservations', async () => {
    const calls = stubFetch([])
    await listReservations(new OperationsApi('http://api.test'), 1)
    expect(calls[0].url).toBe('http://api.test/api/seckill/campaigns/1/reservations')
  })

  it('reads the poison log', async () => {
    const calls = stubFetch([])
    await listPoison(new OperationsApi('http://api.test'))
    expect(calls[0].url).toBe('http://api.test/api/seckill/poison')
  })

  it('closes at the activity the operator named', async () => {
    const calls = stubFetch({ allocationId: 1, activityId: 9101, returnedQuantity: 7 })
    await closeCampaign(new OperationsApi('http://api.test'), 1, 9101)
    expect(calls[0].url).toBe('http://api.test/api/seckill/campaigns/1/close')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ activityId: 9101 })
  })
})

describe('the seckill campaign page', () => {
  class FakeApi extends OperationsApi {
    campaigns: Campaign[] = [campaign()]
    reservations: Reservation[] = [reservation()]
    poison: PoisonMessage[] = [poison()]
    closed: { allocationId: number; activityId: number }[] = []
    failList: ApiError | null = null
    failClose: ApiError | null = null

    override async get<T>(path: string): Promise<T> {
      if (this.failList) {
        throw this.failList
      }
      if (path.startsWith('/api/seckill/poison')) {
        return this.poison as unknown as T
      }
      if (path.includes('/reservations')) {
        return this.reservations as unknown as T
      }
      return this.campaigns as unknown as T
    }

    override async post<T>(path: string, body?: unknown): Promise<T> {
      if (this.failClose) {
        throw this.failClose
      }
      const match = /^\/api\/seckill\/campaigns\/(\d+)\/close$/.exec(path)
      if (!match) {
        throw new Error(`unexpected POST ${path}`)
      }
      const allocationId = Number(match[1])
      const activityId = (body as { activityId: number }).activityId
      this.closed.push({ allocationId, activityId })
      this.campaigns = this.campaigns.map((c) =>
        c.allocationId === allocationId
          ? { ...c, returned: c.returned + c.sellable, sellable: 0 }
          : c,
      )
      return { allocationId, activityId, returnedQuantity: 7, closedAt: '2026-12-09T10:00:00Z' } as unknown as T
    }
  }

  it('shows the reconciliation, not one number to trust', async () => {
    const wrapper = mount(SeckillCampaigns, { props: { api: new FakeApi() } })
    await flushPromises()

    const row = wrapper.find('[data-test="campaign-1"]')
    expect(row.text()).toContain('9101')
    expect(row.text()).toContain('10')
    expect(wrapper.find('[data-test="sellable-1"]').text()).toContain('7')
  })

  it('closes at the activity the row showed, then re-reads', async () => {
    const api = new FakeApi()
    const wrapper = mount(SeckillCampaigns, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="close-1"]').trigger('click')
    await flushPromises()

    expect(api.closed).toEqual([{ allocationId: 1, activityId: 9101 }])
    expect(wrapper.find('[data-test="sellable-1"]').text()).toContain('0')
  })

  it('shows a refused close as an error, not as a closed campaign', async () => {
    const api = new FakeApi()
    api.failClose = new ApiError(409, 'allocation 1 does not belong to activity 9999')
    const wrapper = mount(SeckillCampaigns, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="close-1"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toBe('allocation 1 does not belong to activity 9999')
    expect(wrapper.find('[data-test="sellable-1"]').text()).toContain('7')
  })

  it('shows the reservations of the selected campaign', async () => {
    const wrapper = mount(SeckillCampaigns, { props: { api: new FakeApi() } })
    await flushPromises()

    await wrapper.find('[data-test="reservations-1"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="reservation-11"]').text()).toContain('R1')
  })

  it('shows the poison log, with the reason a command was refused', async () => {
    const wrapper = mount(SeckillCampaigns, { props: { api: new FakeApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="poison-3"]').text()).toContain('allocation was never issued')
  })

  it('refuses a non-numeric activity filter without calling the server', async () => {
    class CountingApi extends FakeApi {
      reads = 0
      override async get<T>(path: string): Promise<T> {
        this.reads++
        return super.get<T>(path)
      }
    }
    const api = new CountingApi()
    const wrapper = mount(SeckillCampaigns, { props: { api } })
    await flushPromises()
    const before = api.reads

    await wrapper.find('[data-test="activity-filter"]').setValue('abc')
    await wrapper.find('[data-test="refresh"]').trigger('click')
    await flushPromises()

    expect(api.reads).toBe(before)
    expect(wrapper.find('[data-test="error"]').text()).toBe('活动编号必须是数字')
  })

  it('shows a refused list as an error, not as no campaigns', async () => {
    const api = new FakeApi()
    api.failList = new ApiError(403, '只有平台运营可以查看秒杀活动')
    const wrapper = mount(SeckillCampaigns, { props: { api } })
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toBe('只有平台运营可以查看秒杀活动')
    expect(wrapper.find('[data-test="no-campaigns"]').exists()).toBe(false)
  })

  it('does not claim there are no campaigns before the read answers', async () => {
    class HangingApi extends FakeApi {
      override async get<T>(_path: string): Promise<T> {
        return new Promise<T>(() => {})
      }
    }
    const wrapper = mount(SeckillCampaigns, { props: { api: new HangingApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="no-campaigns"]').exists()).toBe(false)
  })
})

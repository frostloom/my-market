import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import DisputeQueue from './DisputeQueue.vue'
import { OperationsApi, ApiError } from '../shared/api'
import type { AfterSaleRequest } from './afterSales'

/**
 * The platform's after-sale arbitration queue.
 *
 * <p>What is pinned: the queue is read from the server rather than guessed, the
 * state filter is passed through, a refund sends the generation the row showed,
 * and a refusal is shown rather than swallowed. A 403 is the token's problem,
 * not an empty queue.
 */
class FakeApi extends OperationsApi {
  requests: AfterSaleRequest[] = [
    {
      requestId: 41,
      lineId: 91,
      shopId: 7,
      subjectId: 'buyer-1',
      productName: '手冲滤杯',
      quantity: 2,
      refundCents: 25800,
      reason: '漏发了',
      status: 'REQUESTED',
      version: 3,
      generation: 1,
      createdAt: '2026-12-08T10:00:00Z',
    },
    {
      requestId: 42,
      lineId: 92,
      shopId: 7,
      subjectId: 'buyer-2',
      productName: '分享壶',
      quantity: 1,
      refundCents: 24900,
      reason: '破损',
      status: 'REFUNDING',
      version: 4,
      generation: 7,
      createdAt: '2026-12-08T09:00:00Z',
    },
  ]
  reads: string[] = []
  refunds: { requestId: number; generation: number }[] = []
  failRead: ApiError | null = null
  failRefund: ApiError | null = null

  override async get<T>(path: string): Promise<T> {
    this.reads.push(path)
    if (this.failRead) {
      throw this.failRead
    }
    const state = new URLSearchParams(path.split('?')[1] ?? '').get('state')
    return this.requests.filter((r) => !state || r.status === state) as unknown as T
  }

  override async post<T>(path: string, body?: unknown): Promise<T> {
    if (this.failRefund) {
      throw this.failRefund
    }
    const generation = (body as { generation: number }).generation
    const requestId = Number(path.split('/')[3])
    this.refunds.push({ requestId, generation })
    return { requestId, lineId: 92, status: 'SUCCEEDED' } as unknown as T
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(DisputeQueue, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

describe('after-sale arbitration queue', () => {
  it('lists the open requests with the buyer reason and the snapshot amount', async () => {
    const { wrapper, api } = await mounted()
    expect(api.reads).toEqual(['/api/after-sales/queue'])
    expect(wrapper.findAll('[data-test="dispute"]')).toHaveLength(2)
    expect(wrapper.find('[data-test="dispute-reason"]').text()).toContain('漏发了')
    expect(wrapper.find('[data-test="dispute-amount"]').text()).toBe('¥258.00')
  })

  it('offers a refund only for a request the merchant already approved', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="refund-41"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="refund-42"]').exists()).toBe(true)
  })

  it('executes the refund at the generation the row showed', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="refund-42"]').trigger('click')
    await flushPromises()

    expect(api.refunds).toEqual([{ requestId: 42, generation: 7 }])
    expect(wrapper.find('[data-test="notice"]').text()).toContain('42')
  })

  it('passes the state filter through and re-reads', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="state-filter"]').setValue('REFUNDING')
    await flushPromises()

    expect(api.reads).toEqual([
      '/api/after-sales/queue',
      '/api/after-sales/queue?state=REFUNDING',
    ])
    expect(wrapper.findAll('[data-test="dispute"]')).toHaveLength(1)
  })

  it('shows a stale refusal and re-reads instead of retrying blind', async () => {
    const api = new FakeApi()
    api.failRefund = new ApiError(409, 'request 42 generation 7 was superseded by 8')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="refund-42"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toContain('superseded')
    expect(api.reads).toHaveLength(2)
  })

  it('says the token is not an operator rather than showing an empty queue', async () => {
    const api = new FakeApi()
    api.failRead = new ApiError(403, 'buyer is not a platform operator')
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="error"]').text()).toContain('not a platform operator')
    expect(wrapper.find('[data-test="no-disputes"]').exists()).toBe(false)
  })
})

import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import FulfillmentQueue from './FulfillmentQueue.vue'
import { OperationsApi, ApiError } from '../shared/api'
import { listQueue, retryUnit, type FulfillmentUnit } from './fulfillment'

/**
 * The operator's fulfilment queue.
 *
 * <p>What is pinned: the queue is read from the server rather than guessed, the
 * state filter is passed through, a retry sends the version the row showed, and
 * a refusal is shown rather than swallowed. An unreachable queue is not "nothing
 * to do".
 */

function unit(overrides: Partial<FulfillmentUnit> = {}): FulfillmentUnit {
  return {
    taskId: 7,
    groupId: 1,
    orderId: 100,
    lineId: 10,
    kind: 'AI_CREDIT',
    quantity: 1,
    amountCents: 1990,
    state: 'FAILED',
    attempts: 3,
    version: 1,
    nextRunAt: '2026-12-09T10:00:00Z',
    leaseOwner: null,
    leaseUntil: null,
    lastError: 'billing refused',
    shipmentRef: null,
    retryable: true,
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

describe('the fulfilment client matches FulfillmentController', () => {
  it('reads the queue without a filter by default', async () => {
    const calls = stubFetch([])
    await listQueue(new OperationsApi('http://api.test'))
    expect(calls[0].url).toBe('http://api.test/api/fulfillment/queue')
  })

  it('passes the state filter through', async () => {
    const calls = stubFetch([])
    await listQueue(new OperationsApi('http://api.test'), 'FAILED')
    expect(calls[0].url).toBe('http://api.test/api/fulfillment/queue?state=FAILED')
  })

  it('retries at the version the row showed', async () => {
    const calls = stubFetch(unit({ state: 'READY', version: 2 }))
    await retryUnit(new OperationsApi('http://api.test'), 7, 1)
    expect(calls[0].url).toBe('http://api.test/api/fulfillment/7/retry')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ expectedVersion: 1 })
  })
})

describe('the fulfilment queue page', () => {
  class FakeApi extends OperationsApi {
    rows: FulfillmentUnit[] = [unit()]
    retried: { taskId: number; expectedVersion: number }[] = []
    failRetry: ApiError | null = null
    failQueue: ApiError | null = null

    override async get<T>(path: string): Promise<T> {
      if (this.failQueue) {
        throw this.failQueue
      }
      const state = new URL(`http://x${path}`).searchParams.get('state')
      return this.rows.filter((r) => (state ? r.state === state : true)) as unknown as T
    }

    override async post<T>(path: string, body?: unknown): Promise<T> {
      if (this.failRetry) {
        throw this.failRetry
      }
      const match = /^\/api\/fulfillment\/(\d+)\/retry$/.exec(path)
      if (!match) {
        throw new Error(`unexpected POST ${path}`)
      }
      const taskId = Number(match[1])
      this.retried.push({ taskId, expectedVersion: (body as { expectedVersion: number }).expectedVersion })
      const row = { ...this.rows.find((r) => r.taskId === taskId)!, state: 'READY' as const, attempts: 0, version: 2 }
      this.rows = this.rows.map((r) => (r.taskId === taskId ? row : r))
      return row as unknown as T
    }
  }

  it('shows a failed unit with why it stopped', async () => {
    const wrapper = mount(FulfillmentQueue, { props: { api: new FakeApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="unit-7"]').text()).toContain('AI_CREDIT')
    expect(wrapper.find('[data-test="unit-7"]').text()).toContain('billing refused')
    expect(wrapper.find('[data-test="unit-state"]').text()).toBe('失败')
  })

  it('retries at the version the row showed, then re-reads', async () => {
    const api = new FakeApi()
    const wrapper = mount(FulfillmentQueue, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="retry-7"]').trigger('click')
    await flushPromises()

    expect(api.retried).toEqual([{ taskId: 7, expectedVersion: 1 }])
    expect(wrapper.find('[data-test="unit-state"]').text()).toBe('待执行')
  })

  it('does not offer a retry for a unit the server says is not retryable', async () => {
    const api = new FakeApi()
    api.rows = [unit({ state: 'EXECUTING', retryable: false })]
    const wrapper = mount(FulfillmentQueue, { props: { api } })
    await flushPromises()

    expect(wrapper.find('[data-test="retry-7"]').exists()).toBe(false)
  })

  it('passes the state filter to the server', async () => {
    const api = new FakeApi()
    api.rows = [unit({ taskId: 7, state: 'FAILED' }), unit({ taskId: 8, state: 'RESULT_UNKNOWN', lastError: 'timeout' })]
    const wrapper = mount(FulfillmentQueue, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="filter-FAILED"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="unit-7"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="unit-8"]').exists()).toBe(false)
  })

  it('shows a refused retry as an error, not as a revived unit', async () => {
    const api = new FakeApi()
    api.failRetry = new ApiError(409, '订单已被另一名运营重试')
    const wrapper = mount(FulfillmentQueue, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="retry-7"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toBe('订单已被另一名运营重试')
    expect(wrapper.find('[data-test="unit-state"]').text()).toBe('失败')
  })

  it('shows a refused queue as an error, not as an empty queue', async () => {
    const api = new FakeApi()
    api.failQueue = new ApiError(403, '只有平台运营可以查看履约队列')
    const wrapper = mount(FulfillmentQueue, { props: { api } })
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toBe('只有平台运营可以查看履约队列')
    expect(wrapper.find('[data-test="no-units"]').exists()).toBe(false)
  })

  it('does not claim the queue is empty before the read answers', async () => {
    class HangingApi extends FakeApi {
      override async get<T>(_path: string): Promise<T> {
        return new Promise<T>(() => {})
      }
    }
    const wrapper = mount(FulfillmentQueue, { props: { api: new HangingApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="no-units"]').exists()).toBe(false)
  })
})

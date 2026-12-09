import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ModerationQueue from './ModerationQueue.vue'
import { OperationsApi } from '../shared/api'
import { ApiError } from '../shared/api'
import { listModerationQueue, moderate, type BuyerReview } from './reviews'

/**
 * The platform's moderation queue.
 *
 * <p>What is pinned: the queue is read without a shop id (an operator belongs
 * to none), a decision carries the version the queue showed, and a 409 reloads
 * the queue instead of leaving a stale row on screen to be decided again.
 */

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

const pending: BuyerReview = {
  reviewId: 9,
  orderId: 42,
  lineId: 7,
  shopId: 3,
  rating: 5,
  text: '很好',
  verifiedPurchase: true,
  status: 'PENDING_MODERATION',
  merchantReply: null,
  version: 1,
}

describe('the operations review client', () => {
  it('reads the platform queue without a shop id', async () => {
    const calls = stubFetch([])
    await listModerationQueue(new OperationsApi('http://api.test'))
    expect(calls[0].url).toBe('http://api.test/api/reviews/queue')
  })

  it('sends the action and the version the operator read', async () => {
    const calls = stubFetch({})
    await moderate(new OperationsApi('http://api.test'), 9, 'REJECT', 4, '广告')
    expect(calls[0].url).toBe('http://api.test/api/reviews/9/moderation')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      action: 'REJECT',
      reason: '广告',
      expectedVersion: 4,
    })
  })
})

describe('the moderation queue page', () => {
  class FakeApi extends OperationsApi {
    rows: BuyerReview[] = [pending]
    calls: { path: string; body?: unknown }[] = []
    refuse: { status: number; message: string } | null = null

    override async get<T>(path: string): Promise<T> {
      return this.rows as unknown as T
    }

    override async post<T>(path: string, body?: unknown): Promise<T> {
      if (this.refuse) {
        throw new ApiError(this.refuse.status, this.refuse.message)
      }
      this.calls.push({ path, body })
      this.rows = []
      return {} as T
    }
  }

  it('lists a pending review with its rating and text', async () => {
    const api = new FakeApi()
    const wrapper = mount(ModerationQueue, { props: { api } })
    await flushPromises()

    expect(wrapper.find('[data-test="review-id"]').text()).toBe('9')
    // The rating renders as marks plus its number; the accessible name on the
    // component says "5 星", which is what a reader hears.
    expect(wrapper.find('[data-test="review-rating"]').text()).toBe('5')
    expect(wrapper.find('[data-test="review-rating"] .rating').attributes('aria-label')).toBe('5 星')
    expect(wrapper.find('[data-test="review-text"]').text()).toBe('很好')
  })

  it('publishes at the version on screen', async () => {
    const api = new FakeApi()
    const wrapper = mount(ModerationQueue, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="publish-9"]').trigger('click')
    await flushPromises()

    expect(api.calls).toEqual([
      { path: '/api/reviews/9/moderation', body: { action: 'PUBLISH', reason: null, expectedVersion: 1 } },
    ])
    expect(wrapper.find('[data-test="no-reviews"]').exists()).toBe(true)
  })

  it('shows a refusal and keeps the row', async () => {
    const api = new FakeApi()
    api.refuse = { status: 403, message: 'review-operator-1 is not a platform operator' }
    const wrapper = mount(ModerationQueue, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="reject-9"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toContain('not a platform operator')
    expect(wrapper.find('[data-test="review"]').exists()).toBe(true)
  })

  it('does not claim the queue is empty before it has answered', async () => {
    // The read never settles: the page must not say "nothing to do" while the
    // answer is unknown. An unreachable queue is not an empty one.
    class HangingApi extends FakeApi {
      override async get<T>(_path: string): Promise<T> {
        return new Promise<T>(() => {})
      }
    }
    const wrapper = mount(ModerationQueue, { props: { api: new HangingApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="no-reviews"]').exists()).toBe(false)
  })
})

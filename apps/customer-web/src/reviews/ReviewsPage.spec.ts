import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ReviewsPage from './ReviewsPage.vue'
import { ApiClient, ApiError } from '../shared/api'
import type { Review } from './reviews'

/**
 * The review page submits against the line the buyer names and shows the
 * server's refusal rather than claiming success.
 *
 * <p>The page does not decide whether a line is reviewable — the server does.
 * What is pinned here is that a refused submit leaves the list alone and puts
 * the server's message on screen, and that a withdrawal sends the version the
 * list showed.
 */
class FakeApi extends ApiClient {
  reviews: Review[] = []
  submitted: { orderId: number; lineId: number; rating: number; text: string }[] = []
  withdrawn: { reviewId: number; expectedVersion: number }[] = []
  failSubmit: ApiError | null = null

  override async get<T>(path: string): Promise<T> {
    if (path === '/api/me/reviews') {
      return this.reviews as unknown as T
    }
    throw new Error(`unexpected GET ${path}`)
  }

  override async post<T>(path: string, body?: unknown): Promise<T> {
    const match = /^\/api\/orders\/(\d+)\/lines\/(\d+)\/reviews$/.exec(path)
    if (!match) {
      throw new Error(`unexpected POST ${path}`)
    }
    if (this.failSubmit) {
      throw this.failSubmit
    }
    const request = body as { rating: number; text: string }
    this.submitted.push({
      orderId: Number(match[1]),
      lineId: Number(match[2]),
      rating: request.rating,
      text: request.text,
    })
    const created: Review = {
      reviewId: 90 + this.submitted.length,
      orderId: Number(match[1]),
      lineId: Number(match[2]),
      shopId: 1,
      rating: request.rating,
      text: request.text,
      verifiedPurchase: true,
      status: 'PENDING_MODERATION',
      merchantReply: null,
      version: 1,
    }
    this.reviews = [created, ...this.reviews]
    return created as unknown as T
  }

  override async del<T = void>(path: string, body?: unknown): Promise<T> {
    const match = /^\/api\/reviews\/(\d+)$/.exec(path)
    if (!match) {
      throw new Error(`unexpected DELETE ${path}`)
    }
    const reviewId = Number(match[1])
    this.withdrawn.push({ reviewId, expectedVersion: (body as { expectedVersion: number }).expectedVersion })
    this.reviews = this.reviews.filter((r) => r.reviewId !== reviewId)
    return undefined as T
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(ReviewsPage, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

describe('reviews page', () => {
  it('submits the order and line the buyer typed', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="order-id"]').setValue('42')
    await wrapper.find('[data-test="line-id"]').setValue('7')
    await wrapper.find('[data-test="rate-4"]').trigger('click')
    await wrapper.find('[data-test="text"]').setValue('很好')
    await wrapper.find('[data-test="submit"]').trigger('click')
    await flushPromises()

    expect(api.submitted).toEqual([{ orderId: 42, lineId: 7, rating: 4, text: '很好' }])
    expect(wrapper.find('[data-test="notice"]').text()).toContain('审核通过')
  })

  it('shows the server refusal instead of a review that does not exist', async () => {
    const api = new FakeApi()
    api.failSubmit = new ApiError(409, 'order 42 line 7 has not been delivered')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="order-id"]').setValue('42')
    await wrapper.find('[data-test="line-id"]').setValue('7')
    await wrapper.find('[data-test="submit"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toBe('order 42 line 7 has not been delivered')
    expect(wrapper.find('[data-test="no-reviews"]').exists()).toBe(true)
  })

  it('does not call the server without an order and line', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="submit"]').trigger('click')
    await flushPromises()

    expect(api.submitted).toEqual([])
    expect(wrapper.find('[data-test="error"]').text()).toContain('订单号')
  })

  it('withdraws at the version the list showed', async () => {
    const api = new FakeApi()
    api.reviews = [
      {
        reviewId: 5,
        orderId: 42,
        lineId: 7,
        shopId: 1,
        rating: 5,
        text: '很好',
        verifiedPurchase: true,
        status: 'PUBLISHED',
        merchantReply: '感谢',
        version: 3,
      },
    ]
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="withdraw-5"]').trigger('click')
    await flushPromises()

    expect(api.withdrawn).toEqual([{ reviewId: 5, expectedVersion: 3 }])
    expect(wrapper.find('[data-test="review"]').exists()).toBe(false)
  })

  it('labels the moderation state and the verified badge', async () => {
    const api = new FakeApi()
    api.reviews = [
      {
        reviewId: 5,
        orderId: 42,
        lineId: 7,
        shopId: 1,
        rating: 5,
        text: '很好',
        verifiedPurchase: true,
        status: 'PENDING_MODERATION',
        merchantReply: null,
        version: 1,
      },
    ]
    const { wrapper } = await mounted(api)

    expect(wrapper.find('[data-test="review-status"]').text()).toBe('审核中')
    expect(wrapper.find('[data-test="verified"]').text()).toBe('已验证购买')
  })

  it('does not claim there are no reviews before the read answers', async () => {
    // An unreachable API is not an empty history. The page must not tell a
    // buyer with reviews that they have none.
    class HangingApi extends FakeApi {
      override async get<T>(_path: string): Promise<T> {
        return new Promise<T>(() => {})
      }
    }
    const wrapper = mount(ReviewsPage, { props: { api: new HangingApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="no-reviews"]').exists()).toBe(false)
  })
})

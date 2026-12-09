import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ShopReviewsPage from './ShopReviewsPage.vue'
import { ApiError, MerchantApi, type Review } from '../shared/api'

/**
 * The shop's reviews.
 *
 * <p>What is pinned: the merchant can reply, the reply carries the version the
 * list showed, and the page never offers publish or hide — those are the
 * platform's decisions.
 */
class FakeApi extends MerchantApi {
  reviews: Review[] = [
    {
      reviewId: 5,
      orderId: 4411,
      lineId: 92,
      shopId: 7,
      rating: 5,
      text: '滤纸很厚实',
      verifiedPurchase: true,
      status: 'PUBLISHED',
      merchantReply: null,
      version: 2,
    },
  ]
  replied: { reviewId: number; reply: string; version: number }[] = []
  failReply: ApiError | null = null

  override async listReviews(shopId: number): Promise<Review[]> {
    return this.reviews.filter((r) => r.shopId === shopId)
  }

  override async replyToReview(reviewId: number, reply: string, expectedVersion: number) {
    if (this.failReply) {
      throw this.failReply
    }
    this.replied.push({ reviewId, reply, version: expectedVersion })
    const found = this.reviews.find((r) => r.reviewId === reviewId)!
    return { ...found, merchantReply: reply, version: expectedVersion + 1 }
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(ShopReviewsPage, { props: { api, shopId: 7 } })
  await flushPromises()
  return { wrapper, api }
}

describe('merchant reviews page', () => {
  it('shows the review and its moderation state', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="review-text"]').text()).toBe('滤纸很厚实')
    expect(wrapper.find('[data-test="review-status"]').text()).toBe('已发布')
  })

  it('does not offer publish or hide to the merchant', async () => {
    const { wrapper } = await mounted()
    // The heading may explain that publishing is the platform's job; what the
    // merchant must not have is a button that does it.
    const buttons = wrapper.findAll('button').map((b) => b.text())
    expect(buttons.some((t) => t.includes('发布'))).toBe(false)
    expect(buttons.some((t) => t.includes('隐藏'))).toBe(false)
  })

  it('replies at the version the list showed', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="reply-5"]').trigger('click')
    await wrapper.find('[data-test="reply-text-5"]').setValue('谢谢支持！')
    await wrapper.find('[data-test="send-reply-5"]').trigger('click')
    await flushPromises()

    expect(api.replied).toEqual([{ reviewId: 5, reply: '谢谢支持！', version: 2 }])
    expect(wrapper.find('[data-test="notice"]').text()).toContain('已回复')
  })

  it('refuses an empty reply without calling the server', async () => {
    const { wrapper, api } = await mounted()
    await wrapper.find('[data-test="reply-5"]').trigger('click')
    await wrapper.find('[data-test="send-reply-5"]').trigger('click')
    await flushPromises()

    expect(api.replied).toEqual([])
    expect(wrapper.find('[data-test="error"]').text()).toContain('回复内容')
  })

  it('shows the server refusal', async () => {
    const api = new FakeApi()
    api.failReply = new ApiError(409, '评价已被平台处理')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="reply-5"]').trigger('click')
    await wrapper.find('[data-test="reply-text-5"]').setValue('谢谢')
    await wrapper.find('[data-test="send-reply-5"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toContain('评价已被平台处理')
  })

  it('says there are no reviews rather than an empty list', async () => {
    const api = new FakeApi()
    api.reviews = []
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="no-reviews"]').exists()).toBe(true)
  })
})

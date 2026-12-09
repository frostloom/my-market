import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import WelfarePage from './WelfarePage.vue'
import { ApiClient, ApiError } from '../shared/api'
import type { Coupon, CouponOffer } from './welfare'

class FakeApi extends ApiClient {
  coupons: Coupon[] = []
  offers: CouponOffer[] = []
  failClaim: ApiError | null = null
  claimed: number[] = []

  override async get<T>(path: string): Promise<T> {
    if (path === '/api/me/coupons') {
      return { coupons: this.coupons, offers: this.offers } as unknown as T
    }
    throw new Error(`unexpected GET ${path}`)
  }

  override async post<T>(path: string): Promise<T> {
    if (this.failClaim) {
      throw this.failClaim
    }
    const templateId = Number(path.split('/')[4])
    this.claimed.push(templateId)
    // The server's answer: a new instance of the template, and the offer is no
    // longer claimable for this buyer.
    this.offers = this.offers.map((offer) =>
      offer.templateId === templateId
        ? { ...offer, claimedBySubject: true, claimable: false }
        : offer,
    )
    const claimed: Coupon = {
      couponId: 100 + templateId,
      status: 'AVAILABLE',
      title: this.offers.find((offer) => offer.templateId === templateId)?.title ?? '',
    }
    this.coupons = [...this.coupons, claimed]
    return claimed as unknown as T
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(WelfarePage, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

describe('welfare page', () => {
  /**
   * Fails if the page draws a claim button the server did not offer. The
   * server's `claimable` is the only thing that knows whether this buyer may
   * claim now; a page that guessed would offer a button that fails.
   */
  it('offers a claim only where the server says it is claimable', async () => {
    const api = new FakeApi()
    api.offers = [
      { templateId: 1, title: '满100减10', discountCents: 1000, claimedBySubject: false, claimable: true },
      { templateId: 2, title: '满50减5', discountCents: 500, claimedBySubject: false, claimable: false },
    ]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="claim-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="claim-2"]').exists()).toBe(false)
  })

  /**
   * Fails if "already yours" is shown as "sold out". The two are different
   * answers, and the buyer who holds the coupon must not be told it ran out.
   */
  it('says already-held rather than unavailable', async () => {
    const api = new FakeApi()
    api.offers = [
      { templateId: 3, title: '新客券', discountCents: 500, claimedBySubject: true, claimable: false },
    ]
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="offer-unavailable"]').text()).toBe('已领取')
  })

  /**
   * Fails if the claim names the offer's template rather than some other id,
   * or if the page does not re-read after claiming. The re-read is what shows
   * the instance the server minted.
   */
  it('claims the template and re-reads both lists', async () => {
    const api = new FakeApi()
    api.offers = [
      { templateId: 7, title: '满100减10', discountCents: 1000, claimedBySubject: false, claimable: true },
    ]
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="claim-7"]').trigger('click')
    await flushPromises()
    expect(api.claimed).toEqual([7])
    expect(wrapper.find('[data-test="claim-7"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="coupon-status"]').text()).toBe('可用')
  })

  /**
   * Fails if a refusal is shown as success. The server's message is what the
   * buyer sees, and no "claimed" notice appears.
   */
  it('shows a refusal instead of claiming success', async () => {
    const api = new FakeApi()
    api.offers = [
      { templateId: 1, title: '满100减10', discountCents: 1000, claimedBySubject: false, claimable: true },
    ]
    api.failClaim = new ApiError(409, '已领完')
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="claim-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="error"]').text()).toBe('已领完')
    expect(wrapper.find('[data-test="notice"]').exists()).toBe(false)
  })

  /** Fails if a buyer with nothing sees a blank page instead of the two empty states. */
  it('shows an empty state for each list', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="no-offers"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="no-coupons"]').exists()).toBe(true)
  })
})

/**
 * Welfare (coupons) for the customer app.
 *
 * <p>Claiming is a write: the server's claim is idempotent on the operation id,
 * so a retried click claims once. The module takes the shared ApiClient rather
 * than a second HTTP layer — the app must not grow a duplicate request path.
 *
 * <p>The claim names a <em>template</em>, not an instance: the buyer is
 * acquiring one, and the server mints the instance. Sending an instance id here
 * would be a claim against a coupon that does not exist yet.
 *
 * <p>Every test names the change that would break it.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiClient, ApiError } from '../shared/api'
import { claimCoupon, listWelfare } from './welfare'

function stubFetch(body: unknown, status = 200) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    // A 204 carries no body; the Response constructor refuses one.
    const payload = status === 204 ? null : JSON.stringify(body)
    return Promise.resolve(
      new Response(payload, { status, headers: { 'Content-Type': 'application/json' } }),
    )
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('customer welfare', () => {
  /**
   * Fails if the claim posts to an instance path or without an operation id.
   * The server's route is by template — an instance does not exist until the
   * claim writes it — and the claim is idempotent on the operation key.
   */
  it('claimCouponPostsTheTemplateAndAFreshOperationId', async () => {
    const calls = stubFetch({ couponId: 9, status: 'AVAILABLE', title: '满 100 减 20' }, 201)

    const claimed = await claimCoupon(new ApiClient('http://api.test'), 42)

    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe('http://api.test/api/me/coupons/42/claim')
    expect(calls[0].init?.method).toBe('POST')
    const body = JSON.parse(String(calls[0].init?.body))
    expect(typeof body.operationId).toBe('string')
    expect(body.operationId.length).toBeGreaterThan(10)
    expect(claimed.couponId).toBe(9)
  })

  /**
   * Fails if two clicks share one operation id. The second click would be a
   * replay of the first and silently claim nothing.
   */
  it('twoClaimsCarryDifferentOperationIds', async () => {
    const calls = stubFetch({ couponId: 1, status: 'AVAILABLE', title: '券' }, 201)
    const client = new ApiClient('http://api.test')

    await claimCoupon(client, 1)
    await claimCoupon(client, 1)

    const keys = calls.map((call) => JSON.parse(String(call.init?.body)).operationId)
    expect(keys[0]).not.toBe(keys[1])
  })

  /**
   * Fails if a server refusal is swallowed. A coupon that is already claimed,
   * expired or not the buyer's must surface as an error the page can show —
   * a silent success tells the user something false.
   */
  it('claimCoupon surfaces a refusal', async () => {
    stubFetch({ error: { code: 'ILLEGAL_STATE', message: 'coupon unavailable' } }, 409)

    await expect(claimCoupon(new ApiClient('http://api.test'), 42)).rejects.toBeInstanceOf(ApiError)
  })

  /**
   * Fails if the read trusts a bare array. The server answers with two lists —
   * held coupons and offered templates — and a page that read the wrong shape
   * would render an empty welfare page for a buyer who has both.
   */
  it('listWelfare reads both lists', async () => {
    stubFetch({
      coupons: [{ couponId: 1, status: 'LOCKED', title: '满 100 减 20' }],
      offers: [
        { templateId: 7, title: '新客券', discountCents: 500, claimedBySubject: false, claimable: true },
      ],
    })

    const welfare = await listWelfare(new ApiClient('http://api.test'))

    expect(welfare.coupons).toHaveLength(1)
    expect(welfare.coupons[0].status).toBe('LOCKED')
    expect(welfare.offers).toHaveLength(1)
    expect(welfare.offers[0].templateId).toBe(7)
    expect(welfare.offers[0].claimable).toBe(true)
  })

  /**
   * Fails if a missing list becomes `undefined`. An older or partial response
   * must render as empty, not crash the page on `.length`.
   */
  it('listWelfare tolerates a missing list', async () => {
    stubFetch({})

    const welfare = await listWelfare(new ApiClient('http://api.test'))

    expect(welfare.coupons).toEqual([])
    expect(welfare.offers).toEqual([])
  })
})

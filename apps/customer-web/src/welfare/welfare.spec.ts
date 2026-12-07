/**
 * Welfare (coupons) for the customer app.
 *
 * <p>Claiming is a write: the server's claim is idempotent on the operation id,
 * so a retried click claims once. The module takes the shared ApiClient rather
 * than a second HTTP layer — the app must not grow a duplicate request path.
 *
 * <p>Every test names the change that would break it.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiClient, ApiError } from '../shared/api'
import { claimCoupon, listCoupons } from './welfare'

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
   * Fails if the claim posts a body without the coupon id or without an
   * operation id. The server's claim is idempotent on that key: a retried click
   * with no key claims twice, and two clicks sharing one key claim once.
   */
  it('claimCoupon posts the id and a fresh operation id', async () => {
    const calls = stubFetch({}, 204)

    await claimCoupon(new ApiClient('http://api.test'), 42)

    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe('http://api.test/api/me/coupons/42/claim')
    expect(calls[0].init?.method).toBe('POST')
    const body = JSON.parse(String(calls[0].init?.body))
    expect(typeof body.operationId).toBe('string')
    expect(body.operationId.length).toBeGreaterThan(10)
  })

  /**
   * Fails if a server refusal is swallowed. A coupon that is already claimed,
   * expired or not the buyer's must surface as an error the page can show —
   * a silent success tells the user something false.
   */
  it('claimCoupon surfaces a refusal', async () => {
    stubFetch({ error: { code: 'MALL_20002', message: 'coupon unavailable' } }, 409)

    await expect(claimCoupon(new ApiClient('http://api.test'), 42)).rejects.toBeInstanceOf(ApiError)
  })

  /**
   * Fails if the list is trusted as a bare array. The server's shape is the
   * contract; a page that reads the wrong field renders an empty welfare page
   * for a buyer who holds coupons.
   */
  it('listCoupons reads the server shape', async () => {
    stubFetch({ coupons: [{ couponId: 1, status: 'AVAILABLE', title: '满 100 减 10' }] })

    const coupons = await listCoupons(new ApiClient('http://api.test'))

    expect(coupons).toHaveLength(1)
    expect(coupons[0].couponId).toBe(1)
    expect(coupons[0].status).toBe('AVAILABLE')
  })
})

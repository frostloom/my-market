import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiClient } from '../shared/api'
import { submitReview, withdrawReview } from './reviews'

/**
 * The review endpoints, as the customer client calls them.
 *
 * <p>Every path was read from `ReviewController`. The submit is a POST under
 * the order line and carries the command key; the withdrawal is a DELETE whose
 * body names the version the page read — a DELETE with no body would let a
 * stale tab remove a row a moderator had just acted on.
 */

function stubFetch(body: unknown = {}, status = 200) {
  const calls: { url: string; init?: RequestInit }[] = []
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return Promise.resolve(
      new Response(status === 204 ? null : JSON.stringify(body), {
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

describe('the customer review client matches ReviewController', () => {
  it('submits with POST /api/orders/{orderId}/lines/{lineId}/reviews', async () => {
    const calls = stubFetch({ reviewId: 1 }, 201)
    await submitReview(new ApiClient('http://api.test'), 42, 7, 5, '很好', 'op-1')
    expect(calls[0].url).toBe('http://api.test/api/orders/42/lines/7/reviews')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      rating: 5,
      text: '很好',
      operationId: 'op-1',
    })
  })

  it('withdraws with DELETE /api/reviews/{reviewId} and sends the version', async () => {
    const calls = stubFetch(undefined, 204)
    await withdrawReview(new ApiClient('http://api.test'), 9, 3)
    expect(calls[0].url).toBe('http://api.test/api/reviews/9')
    expect(calls[0].init?.method).toBe('DELETE')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ expectedVersion: 3 })
  })

  it('lists the buyer reviews from GET /api/me/reviews', async () => {
    const calls = stubFetch([])
    await new ApiClient('http://api.test').get('/api/me/reviews')
    expect(calls[0].url).toBe('http://api.test/api/me/reviews')
    expect(calls[0].init?.method ?? 'GET').toBe('GET')
  })
})

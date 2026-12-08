import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiClient } from './api'

/**
 * The client calls the endpoints the services actually expose.
 *
 * <p>Every path and body here was read from the controller that serves it:
 * `CartController`, `OrderController`, `AfterSaleController` in trade-service
 * and `CatalogController`. A client that drifts from one of them fails at
 * runtime with a 404 the page shows as a bare status line, which is why the
 * wire shape is pinned here rather than discovered in the browser.
 *
 * <p>Each test names the change that would break it.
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

describe('the customer client matches the trade service', () => {
  it('lists orders from GET /api/orders', async () => {
    const calls = stubFetch([])
    await new ApiClient('http://api.test').listOrders()
    expect(calls[0].url).toBe('http://api.test/api/orders')
    expect(calls[0].init?.method ?? 'GET').toBe('GET')
  })

  it('sets a line quantity with PATCH /api/cart/lines/{skuId}', async () => {
    const calls = stubFetch({ lines: [] })
    await new ApiClient('http://api.test').setCartQuantity('42', 3)
    expect(calls[0].url).toBe('http://api.test/api/cart/lines/42')
    expect(calls[0].init?.method).toBe('PATCH')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ quantity: 3 })
  })

  it('removes a line with DELETE /api/cart/lines/{skuId}', async () => {
    const calls = stubFetch({ lines: [] })
    await new ApiClient('http://api.test').removeCartLine('42')
    expect(calls[0].url).toBe('http://api.test/api/cart/lines/42')
    expect(calls[0].init?.method).toBe('DELETE')
  })

  it('previews with POST /api/checkout/preview and sends the coupon ids', async () => {
    const calls = stubFetch({ previewId: 1, hash: 'h', payableCents: 100 })
    await new ApiClient('http://api.test').previewCheckout(7, [11, 12])
    expect(calls[0].url).toBe('http://api.test/api/checkout/preview')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      cartVersion: 7,
      couponIds: [11, 12],
    })
  })

  it('requests an after-sale against an order line', async () => {
    const calls = stubFetch({ requestId: 5, lineId: 3, status: 'REQUESTED' }, 201)
    await new ApiClient('http://api.test').requestAfterSale('3', 1, 'damaged', 'op-1')
    expect(calls[0].url).toBe('http://api.test/api/orders/lines/3/after-sales')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      quantity: 1,
      reason: 'damaged',
      operationId: 'op-1',
    })
  })

  it('encodes an order id so a crafted one cannot change the path', async () => {
    const calls = stubFetch({})
    await new ApiClient('http://api.test').getOrder('1/../../admin')
    expect(calls[0].url).toBe('http://api.test/api/orders/1%2F..%2F..%2Fadmin')
  })
})

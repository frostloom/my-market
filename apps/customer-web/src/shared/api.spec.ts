import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiClient } from './api'

/**
 * Where the customer client sends its requests.
 *
 * <p>The app is served by the Vite dev server, but the shopping API is the Java
 * trade service on another origin. A client that can only post to the page's own
 * origin would need a rewrite rule in every deployment; a configurable base URL
 * is one value the build sets, and the default keeps the same-origin case (a
 * reverse proxy in production) working unchanged.
 *
 * <p>Each test names the change that would break it.
 */
function stubFetch() {
  const calls: string[] = []
  vi.stubGlobal('fetch', (input: string) => {
    calls.push(input)
    return Promise.resolve(
      new Response(JSON.stringify({ cartId: 'cart-1', lines: [], shippingCents: 0, payableCents: 0 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('customer api base url', () => {
  /**
   * Fails if the client ignores its base URL. The trade service is a separate
   * origin in development, and a request to the page's own origin would hit the
   * Vite server and 404.
   */
  it('prefixesTheBaseUrl', async () => {
    const calls = stubFetch()

    await new ApiClient('http://127.0.0.1:18092').getCart()

    expect(calls).toEqual(['http://127.0.0.1:18092/api/cart'])
  })

  /**
   * Fails if a client with no base URL stops being same-origin. Production puts
   * the API behind one origin, and a client that required a configured base
   * would break that deployment.
   */
  it('defaultsToSameOrigin', async () => {
    const calls = stubFetch()

    await new ApiClient().getCart()

    expect(calls).toEqual(['/api/cart'])
  })

  /**
   * Fails if a trailing slash produces a doubled separator. The base comes from
   * an environment variable, and an operator who writes a trailing slash must
   * not get a 404 on every request.
   */
  it('doesNotDoubleTheSlash', async () => {
    const calls = stubFetch()

    await new ApiClient('http://127.0.0.1:18092/').getCart()

    expect(calls).toEqual(['http://127.0.0.1:18092/api/cart'])
  })
})

describe('customer api cart command', () => {
  /**
   * Fails if an add carries no operation id. The server's add is idempotent on
   * that key, so a request without one cannot be retried safely: a flaky
   * connection and a double click both add the quantity twice.
   *
   * <p>The client mints the key per call and sends it in the body the server
   * reads; the test pins the wire shape, not the value.
   */
  it('sendsAnOperationIdWithEachAdd', async () => {
    const bodies: unknown[] = []
    vi.stubGlobal('fetch', (_input: string, init?: RequestInit) => {
      bodies.push(JSON.parse(String(init?.body)))
      return Promise.resolve(
        new Response(JSON.stringify({ cartId: 'cart-1', lines: [], shippingCents: 0, payableCents: 0 }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
    })

    await new ApiClient().addToCart('5001', 2)

    const body = bodies[0] as { productId: string; quantity: number; operationId?: string }
    expect(body.productId).toBe('5001')
    expect(body.quantity).toBe(2)
    expect(typeof body.operationId).toBe('string')
    expect(body.operationId).not.toBe('')
  })

  /**
   * Fails if two adds share one key. The key scopes one command; reusing it
   * would make the second add a no-op the buyer never sees.
   */
  it('mintsADistinctOperationIdPerAdd', async () => {
    const bodies: unknown[] = []
    vi.stubGlobal('fetch', (_input: string, init?: RequestInit) => {
      bodies.push(JSON.parse(String(init?.body)))
      return Promise.resolve(
        new Response(JSON.stringify({ cartId: 'cart-1', lines: [], shippingCents: 0, payableCents: 0 }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
    })

    const api = new ApiClient()
    await api.addToCart('5001', 1)
    await api.addToCart('5001', 1)

    const keys = bodies.map((body) => (body as { operationId: string }).operationId)
    expect(new Set(keys).size).toBe(2)
  })
})

describe('customer api catalogue', () => {
  /**
   * Fails if the catalogue path drifts from the one the trade service serves.
   *
   * <p>The page renders whatever this call returns, so a path change on either
   * side is an empty shop with no error: the request 404s, the page shows
   * nothing, and nobody sees a bug. The test pins the one path both ends name.
   */
  it('asksForTheServedCataloguePath', async () => {
    const calls: string[] = []
    vi.stubGlobal('fetch', (input: string) => {
      calls.push(input)
      return Promise.resolve(
        new Response(JSON.stringify([{ productId: '5001', shopId: '7', name: '保温杯', priceCents: 1990 }]), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
    })

    const products = await new ApiClient().listProducts()

    expect(calls).toEqual(['/api/catalog/products'])
    expect(products).toEqual([{ productId: '5001', shopId: '7', name: '保温杯', priceCents: 1990 }])
  })
})

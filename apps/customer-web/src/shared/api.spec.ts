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

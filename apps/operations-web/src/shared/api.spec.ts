import { afterEach, describe, expect, it, vi } from 'vitest'
import { OperationsApi } from './api'

/**
 * Where the operations client sends its requests.
 *
 * <p>The console is served by the Vite dev server, but the merchant API is the
 * Java edge on another origin. A client that can only post to the page's own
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
      new Response(JSON.stringify({ applicationId: 1, status: 'PENDING', version: 1 }), {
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

describe('operations api base url', () => {
  /**
   * Fails if the client ignores its base URL. The trade service is a separate
   * origin in development, and a request to the page's own origin would hit the
   * Vite server and 404.
   */
  it('prefixesTheBaseUrl', async () => {
    const calls = stubFetch()

    await new OperationsApi('http://127.0.0.1:18091').applyAsMerchant('林记百货', '13800000000')

    expect(calls).toEqual(['http://127.0.0.1:18091/api/merchants/applications'])
  })

  /**
   * Fails if a client with no base URL stops being same-origin. Production puts
   * the API behind one origin, and a client that required a configured base
   * would break that deployment.
   */
  it('defaultsToSameOrigin', async () => {
    const calls = stubFetch()

    await new OperationsApi().applyAsMerchant('林记百货', '13800000000')

    expect(calls).toEqual(['/api/merchants/applications'])
  })

  /**
   * Fails if a trailing slash produces a doubled separator. The base comes from
   * an environment variable, and an operator who writes a trailing slash must
   * not get a 404 on every request.
   */
  it('doesNotDoubleTheSlash', async () => {
    const calls = stubFetch()

    await new OperationsApi('http://127.0.0.1:18091/').applyAsMerchant('林记百货', '13800000000')

    expect(calls).toEqual(['http://127.0.0.1:18091/api/merchants/applications'])
  })
})

describe('operations api application contract', () => {
  /**
   * Fails if the client stops decoding the row the edge returns.
   *
   * <p>The edge answers {@code POST /api/merchants/applications} with the
   * stored application — a JSON object whose id is a number. A client that
   * typed the id as a string still decoded it at runtime, so this test pins the
   * *shape*: a bare id in the body (which the edge used to send) leaves every
   * field undefined and the console renders an em dash. The assertion is on
   * the decoded value, not on a cast.
   */
  it('decodesTheApplicationTheEdgeReturns', async () => {
    vi.stubGlobal('fetch', () =>
      Promise.resolve(
        new Response(
          JSON.stringify({
            applicationId: 42,
            shopName: '林记百货',
            contactPhone: '13800000000',
            status: 'PENDING',
            version: 1,
          }),
          { status: 201, headers: { 'Content-Type': 'application/json' } },
        ),
      ),
    )

    const application = await new OperationsApi().applyAsMerchant('林记百货', '13800000000')

    expect(application.applicationId).toBe(42)
    expect(application.status).toBe('PENDING')
    expect(application.version).toBe(1)
  })

  /**
   * Fails if the approve route is not the one the edge maps. The console's
   * approve button is the second half of onboarding, and a route that drifted
   * would answer 404 only in a browser.
   */
  it('postsApprovalToTheMappedRoute', async () => {
    const calls: string[] = []
    vi.stubGlobal('fetch', (input: string) => {
      calls.push(input)
      return Promise.resolve(
        new Response(JSON.stringify({ merchantId: 7, shopId: 7 }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
    })

    const approved = await new OperationsApi().approveApplication(42, 1)

    expect(calls).toEqual(['/api/merchants/applications/42/approve'])
    expect(approved).toEqual({ merchantId: 7, shopId: 7 })
  })
})

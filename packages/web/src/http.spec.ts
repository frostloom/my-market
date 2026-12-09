import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, join, request } from './http'

/**
 * The shared HTTP layer's contract.
 *
 * <p>Both apps depend on this file, so a defect here reaches both. Each test
 * names the change that would break it.
 */
afterEach(() => {
  vi.unstubAllGlobals()
})

describe('join', () => {
  /**
   * Fails if a trailing slash on the configured origin produces `//api/...`.
   * The base is deployment configuration, and an operator may write it either
   * way.
   */
  it('neverDoublesOrDropsTheSeparator', () => {
    expect(join('', '/api/cart')).toBe('/api/cart')
    expect(join('http://edge:8080', '/api/cart')).toBe('http://edge:8080/api/cart')
    expect(join('http://edge:8080/', '/api/cart')).toBe('http://edge:8080/api/cart')
    expect(join('http://edge:8080///', '/api/cart')).toBe('http://edge:8080/api/cart')
  })
})

describe('request', () => {
  /**
   * Fails if a non-2xx is decoded as success. The page would render the
   * server's refusal as data.
   */
  it('turnsANonTwoHundredIntoAnApiErrorCarryingTheServersMessage', async () => {
    vi.stubGlobal('fetch', () =>
      Promise.resolve(
        new Response(JSON.stringify({ error: { message: 'not yours' } }), {
          status: 403,
          headers: { 'Content-Type': 'application/json' },
        }),
      ),
    )
    await expect(request('http://edge', '/api/cart')).rejects.toMatchObject({
      name: 'ApiError',
      status: 403,
      message: 'not yours',
    })
  })

  /**
   * Fails if a successful 204 is parsed as JSON. The write succeeded; parsing
   * an empty body throws and the page reports a failure that did not happen.
   */
  it('treatsA204AsASuccessfulEmptyResult', async () => {
    vi.stubGlobal('fetch', () => Promise.resolve(new Response(null, { status: 204 })))
    await expect(request('http://edge', '/api/cart/lines/1')).resolves.toBeUndefined()
  })

  /**
   * Fails if the shared layer stops sending credentials. The apps rely on the
   * reverse proxy's session cookie being attached.
   */
  it('sendsCredentialsOnEveryRequest', async () => {
    const seen: RequestInit[] = []
    vi.stubGlobal('fetch', (_input: string, init: RequestInit) => {
      seen.push(init)
      return Promise.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 }))
    })
    await request('http://edge', '/api/cart')
    expect(seen[0]?.credentials).toBe('include')
  })
})

describe('ApiError', () => {
  /** Fails if the error type stops carrying the status a page branches on. */
  it('carriesTheStatus', () => {
    const failure = new ApiError(409, 'conflict')
    expect(failure.status).toBe(409)
    expect(failure.message).toBe('conflict')
    expect(failure).toBeInstanceOf(Error)
  })
})

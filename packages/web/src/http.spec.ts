import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, join, request } from './http'

/**
 * The one HTTP layer both apps use.
 *
 * <p>Each test names the change that would break it, because the failure mode
 * here is silent: a wrong `credentials` still returns 200, just as the wrong
 * user.
 */

function stubFetch(status: number, body: unknown = {}) {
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

describe('join', () => {
  it('keeps the path when there is no base url', () => {
    expect(join('', '/api/cart')).toBe('/api/cart')
  })

  it('drops trailing slashes so a configured base cannot produce a double slash', () => {
    expect(join('http://edge:8080/', '/api/cart')).toBe('http://edge:8080/api/cart')
    expect(join('http://edge:8080///', '/api/cart')).toBe('http://edge:8080/api/cart')
  })
})

describe('request', () => {
  it('sends cookies, because the session is an HttpOnly cookie', async () => {
    const calls = stubFetch(200, { ok: true })
    await request('', '/api/me')
    expect(calls[0].init?.credentials).toBe('include')
  })

  it('returns undefined for a 204 instead of parsing an empty body', async () => {
    stubFetch(204)
    await expect(request('', '/api/cart/items/1', { method: 'DELETE' })).resolves.toBeUndefined()
  })

  it('uses the server error message when the body carries one', async () => {
    stubFetch(409, { error: { message: 'sold out' } })
    await expect(request('', '/api/seckill/1/buy', { method: 'POST' })).rejects.toThrow('sold out')
  })

  it('falls back to the status line when the body is not json', async () => {
    vi.stubGlobal('fetch', () =>
      Promise.resolve(new Response('not json', { status: 502 })),
    )
    await expect(request('', '/api/cart')).rejects.toThrow('/api/cart → 502')
  })

  it('throws an ApiError carrying the status', async () => {
    stubFetch(403, { error: 'forbidden' })
    await expect(request('', '/api/admin')).rejects.toBeInstanceOf(ApiError)
  })
})

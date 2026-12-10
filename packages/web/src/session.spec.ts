import { afterEach, describe, expect, it, vi } from 'vitest'
import { request } from './http'
import {
  Session,
  installTokenProvider,
  uninstallTokenProvider,
  type KeyValueStore,
  type OidcConfig,
} from './session'

/**
 * The session the three apps boot from.
 *
 * <p>Each test names the change that would break it. The failures here are the
 * quiet ones: a request that leaves with no bearer is answered 401, which looks
 * exactly like a revoked account.
 */

const CONFIG: OidcConfig = {
  issuer: 'http://127.0.0.1:8080/realms/my-market',
  clientId: 'commerce-edge',
  redirectUri: 'http://127.0.0.1:5173/callback',
  scope: 'openid profile email',
}

function memoryStore(): KeyValueStore {
  const data: Record<string, string> = {}
  return {
    get: (key) => (key in data ? data[key] : null),
    set: (key, value) => {
      data[key] = value
    },
    remove: (key) => {
      delete data[key]
    },
  }
}

function tokenEndpoint(answer: Record<string, unknown>) {
  return (async () =>
    new Response(JSON.stringify(answer), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })) as unknown as typeof fetch
}

afterEach(() => {
  uninstallTokenProvider()
  vi.unstubAllGlobals()
})

describe('Session', () => {
  it('completes a login from the callback and then hands out the bearer', async () => {
    const store = memoryStore()
    const session = new Session(CONFIG, store, tokenEndpoint({
      access_token: 'at',
      expires_in: 300,
    }))

    // The handshake the redirect left behind.
    await session.beginLogin(() => {})
    const state = store.get('my-market.oidc.state')!

    await session.resume(`http://127.0.0.1:5173/callback?code=c&state=${state}`)

    expect(session.accessToken()).toBe('at')
    expect(session.isSignedIn()).toBe(true)
  })

  it('is not signed in before a callback has been redeemed', () => {
    const session = new Session(CONFIG, memoryStore(), tokenEndpoint({}))
    expect(session.isSignedIn()).toBe(false)
    expect(session.accessToken()).toBeNull()
  })

  it('starts a registration that comes back to the same callback as a login', async () => {
    const store = memoryStore()
    const session = new Session(CONFIG, store, tokenEndpoint({
      access_token: 'new-at',
      expires_in: 300,
    }))

    let visited = ''
    await session.beginRegistration((url) => {
      visited = url
    })
    const target = new URL(visited)
    expect(target.pathname).toMatch(/\/protocol\/openid-connect\/registrations$/)

    // Keycloak's registrations endpoint takes the same handshake as an
    // authorize call, so the browser returns to the same callback with a code —
    // and the session signs the new account in without a second path.
    const state = target.searchParams.get('state')!
    await session.resume(`http://127.0.0.1:5173/callback?code=c&state=${state}`)
    expect(session.isSignedIn()).toBe(true)
  })

  it('refreshes a bearer that is about to expire instead of sending it', async () => {
    const store = memoryStore()
    const session = new Session(CONFIG, store, tokenEndpoint({
      access_token: 'first',
      refresh_token: 'rt',
      expires_in: 0,
    }))
    await session.beginLogin(() => {})
    await session.resume(`http://127.0.0.1:5173/callback?code=c&state=${store.get('my-market.oidc.state')}`)

    session.useTokensForTest({
      accessToken: 'stale',
      refreshToken: 'rt',
      idToken: null,
      expiresAt: Date.now() + 1_000,
    })
    const fetchSpy = vi.fn(tokenEndpoint({ access_token: 'fresh', expires_in: 300 }))
    const fresh = await session.accessTokenWithRefresh(fetchSpy)

    expect(fresh).toBe('fresh')
    expect(session.accessToken()).toBe('fresh')
  })

  it('drops the session when the refresh token is refused', async () => {
    const session = new Session(CONFIG, memoryStore(), tokenEndpoint({}))
    session.useTokensForTest({
      accessToken: 'stale',
      refreshToken: 'rt',
      idToken: null,
      expiresAt: Date.now(),
    })
    const refused = (async () =>
      new Response(JSON.stringify({ error: 'invalid_grant' }), {
        status: 400,
        headers: { 'Content-Type': 'application/json' },
      })) as unknown as typeof fetch

    await expect(session.accessTokenWithRefresh(refused)).resolves.toBeNull()
    expect(session.isSignedIn()).toBe(false)
  })
})

describe('installTokenProvider', () => {
  it('attaches the bearer to every request the shared transport sends', async () => {
    const session = new Session(CONFIG, memoryStore(), tokenEndpoint({}))
    session.useTokensForTest({
      accessToken: 'at',
      refreshToken: null,
      idToken: null,
      expiresAt: Date.now() + 300_000,
    })
    installTokenProvider(session)

    const calls: RequestInit[] = []
    vi.stubGlobal('fetch', (_url: string, init?: RequestInit) => {
      calls.push(init ?? {})
      return Promise.resolve(new Response('{}', { status: 200 }))
    })
    await request('', '/api/cart')

    expect(new Headers(calls[0].headers).get('Authorization')).toBe('Bearer at')
  })

  it('sends no bearer when nobody is signed in, rather than a placeholder', async () => {
    const session = new Session(CONFIG, memoryStore(), tokenEndpoint({}))
    installTokenProvider(session)

    const calls: RequestInit[] = []
    vi.stubGlobal('fetch', (_url: string, init?: RequestInit) => {
      calls.push(init ?? {})
      return Promise.resolve(new Response('{}', { status: 200 }))
    })
    await request('', '/api/catalog/products')

    expect(new Headers(calls[0].headers).get('Authorization')).toBeNull()
  })
})

import { webcrypto } from 'node:crypto'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createOidcClient, pkceChallenge } from './index'

if (!globalThis.crypto?.subtle) {
  Object.defineProperty(globalThis, 'crypto', { value: webcrypto })
}

class MemoryStorage implements Storage {
  private items = new Map<string, string>()
  get length() { return this.items.size }
  clear() { this.items.clear() }
  getItem(key: string) { return this.items.get(key) ?? null }
  key(index: number) { return Array.from(this.items.keys())[index] ?? null }
  removeItem(key: string) { this.items.delete(key) }
  setItem(key: string, value: string) { this.items.set(key, value) }
}

const config = {
  issuer: 'http://127.0.0.1:8080/realms/my-market',
  clientId: 'commerce-edge',
  redirectUri: 'http://127.0.0.1:5173/auth/callback',
  postLogoutRedirectUri: 'http://127.0.0.1:5173/',
}

function tokenResponse(payload: Record<string, unknown>) {
  return new Response(JSON.stringify(payload), { status: 200, headers: { 'content-type': 'application/json' } })
}

function fakeJwt(subject: string, roles: string[]) {
  const header = btoa(JSON.stringify({ alg: 'RS256', typ: 'JWT' }))
  const body = btoa(JSON.stringify({ sub: subject, realm_access: { roles } }))
  return `${header}.${body}.signature`
}

describe('oidc client', () => {
  let storage: MemoryStorage
  beforeEach(() => {
    storage = new MemoryStorage()
  })

  it('matches RFC 7636 PKCE challenge vector', async () => {
    await expect(pkceChallenge('dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk')).resolves.toBe(
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
    )
  })

  it('builds an authorization URL with state and PKCE and completes login', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) =>
      tokenResponse({ access_token: fakeJwt('alice', ['customer', 'platform-operator']), refresh_token: 'r1', expires_in: 300 }),
    )
    const client = createOidcClient(config, { fetchImpl: fetchImpl as typeof fetch, storage })
    const authorize = new URL(await client.startLogin('/orders'))
    expect(authorize.origin + authorize.pathname).toBe('http://127.0.0.1:8080/realms/my-market/protocol/openid-connect/auth')
    expect(authorize.searchParams.get('client_id')).toBe('commerce-edge')
    expect(authorize.searchParams.get('code_challenge_method')).toBe('S256')
    expect(authorize.searchParams.get('code_challenge')).toBeTruthy()
    const state = authorize.searchParams.get('state') ?? ''

    const returnTo = await client.completeLogin(`${config.redirectUri}?code=abc&state=${state}`)
    expect(returnTo).toBe('/orders')
    expect(client.isAuthenticated()).toBe(true)
    expect(client.roles()).toEqual(['customer', 'platform-operator'])
    const [url, init] = fetchImpl.mock.calls[0]
    expect(url).toBe('http://127.0.0.1:8080/realms/my-market/protocol/openid-connect/token')
    expect(String(init?.body)).toContain('grant_type=authorization_code')
    expect(String(init?.body)).toContain('code_verifier=')
  })

  it('builds a registration URL at the registrations endpoint and keeps the callback flow', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) =>
      tokenResponse({ access_token: fakeJwt('new-merchant', ['customer']), refresh_token: 'r1', expires_in: 300 }),
    )
    const client = createOidcClient(config, { fetchImpl: fetchImpl as typeof fetch, storage })
    const register = new URL(await client.startRegistration('/merchant/onboarding'))
    expect(register.origin + register.pathname).toBe(
      'http://127.0.0.1:8080/realms/my-market/protocol/openid-connect/registrations',
    )
    expect(register.searchParams.get('client_id')).toBe('commerce-edge')
    expect(register.searchParams.get('code_challenge_method')).toBe('S256')
    expect(register.searchParams.get('state')).toBeTruthy()

    const returnTo = await client.completeLogin(
      `${config.redirectUri}?code=abc&state=${register.searchParams.get('state')}`,
    )
    expect(returnTo).toBe('/merchant/onboarding')
    expect(client.roles()).toEqual(['customer'])
  })

  it('refreshes expired tokens and clears the session on failure', async () => {
    const fetchImpl = vi
      .fn<(url: RequestInfo | URL, init?: RequestInit) => Promise<Response>>()
      .mockResolvedValueOnce(tokenResponse({ access_token: 'a1', refresh_token: 'r1', expires_in: 1 }))
      .mockResolvedValueOnce(tokenResponse({ access_token: 'a2', refresh_token: 'r2', expires_in: 300 }))
    let now = 1_000
    const client = createOidcClient(config, { fetchImpl: fetchImpl as typeof fetch, storage, now: () => now })
    const authorize = new URL(await client.startLogin())
    await client.completeLogin(`${config.redirectUri}?code=abc&state=${authorize.searchParams.get('state')}`)
    now = 10_000
    await expect(client.getAccessToken()).resolves.toBe('a2')

    fetchImpl.mockResolvedValueOnce(new Response(JSON.stringify({ error: 'invalid_grant' }), { status: 400 }))
    vi.spyOn(Date, 'now').mockReturnValue(1_000_000)
    storage.setItem(
      'my-market.oidc.session',
      JSON.stringify({ accessToken: 'old', refreshToken: 'bad', expiresAt: 1, roles: [] }),
    )
    await expect(client.getAccessToken()).resolves.toBeNull()
    expect(client.session()).toBeNull()
  })

  it('decodes UTF-8 claims from the OIDC tokens', async () => {
    const claims = { sub: 'merchant-1', shopName: '山序小店', contactPhone: '13800138000', realm_access: { roles: ['customer'] } }
    const bytes = new TextEncoder().encode(JSON.stringify(claims))
    const binary = Array.from(bytes, (byte) => String.fromCharCode(byte)).join('')
    const body = btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
    const token = `${btoa(JSON.stringify({ alg: 'RS256', typ: 'JWT' }))}.${body}.signature`
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) =>
      tokenResponse({ access_token: token, expires_in: 300 }),
    )
    const client = createOidcClient(config, { fetchImpl: fetchImpl as typeof fetch, storage })
    const authorize = new URL(await client.startLogin('/'))
    await client.completeLogin(`${config.redirectUri}?code=abc&state=${authorize.searchParams.get('state')}`)
    expect(client.session()?.claims?.shopName).toBe('山序小店')
    expect(client.session()?.claims?.contactPhone).toBe('13800138000')
  })

  it('rejects state mismatch and builds logout URL', async () => {
    const client = createOidcClient(config, { storage })
    await expect(client.completeLogin(`${config.redirectUri}?code=abc&state=bad`)).rejects.toThrow('状态无效')
    const url = new URL(client.logout())
    expect(url.pathname).toContain('/protocol/openid-connect/logout')
    expect(url.searchParams.get('post_logout_redirect_uri')).toBe('http://127.0.0.1:5173/')
  })

  it('clears the stored session without starting a logout redirect', () => {
    storage.setItem('my-market.oidc.session', JSON.stringify({ accessToken: 'a1', expiresAt: 1, roles: ['customer'] }))
    const client = createOidcClient(config, { storage })
    expect(client.isAuthenticated()).toBe(true)
    client.clearSession()
    expect(client.isAuthenticated()).toBe(false)
    expect(client.session()).toBeNull()
  })
})

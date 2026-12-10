import { describe, expect, it } from 'vitest'
import {
  authorizationUrl,
  beginLogin,
  beginRegistration,
  completeLogin,
  isExpired,
  logoutUrl,
  pkcePair,
  refreshTokens,
  registrationUrl,
  type KeyValueStore,
  type OidcConfig,
} from './oidc'

/**
 * The OIDC client both frontends use.
 *
 * <p>The realm disables the password grant for `commerce-edge`, so the browser
 * flow is the only way a page obtains a token. Each test names the change that
 * would break it; the failure mode here is silent — a wrong `state` still
 * returns a token, just one an attacker chose.
 */

const CONFIG: OidcConfig = {
  issuer: 'http://127.0.0.1:8080/realms/my-market',
  clientId: 'commerce-edge',
  redirectUri: 'http://127.0.0.1:5173/callback',
  scope: 'openid profile email',
}

function memoryStore(): KeyValueStore & { dump(): Record<string, string> } {
  const data: Record<string, string> = {}
  return {
    get: (key) => (key in data ? data[key] : null),
    set: (key, value) => {
      data[key] = value
    },
    remove: (key) => {
      delete data[key]
    },
    dump: () => ({ ...data }),
  }
}

/** A token endpoint that answers what the test asked for and records the form. */
function tokenEndpoint(answer: Record<string, unknown>, status = 200) {
  const forms: URLSearchParams[] = []
  const impl = (async (_url: string, init?: RequestInit) => {
    forms.push(new URLSearchParams(String(init?.body ?? '')))
    return new Response(JSON.stringify(answer), {
      status,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as unknown as typeof fetch
  return { impl, forms }
}

function b64url(bytes: Uint8Array): string {
  return Buffer.from(bytes).toString('base64url')
}

describe('pkce', () => {
  it('derives the challenge as the base64url SHA-256 of the verifier', async () => {
    const { verifier, challenge } = await pkcePair()
    const digest = new Uint8Array(
      await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier)),
    )
    expect(challenge).toBe(b64url(digest))
    // RFC 7636 §4.1: a 43-character verifier is the shortest allowed.
    expect(verifier.length).toBeGreaterThanOrEqual(43)
  })

  it('mints a fresh pair every call, so two logins never share a verifier', async () => {
    const first = await pkcePair()
    const second = await pkcePair()
    expect(first.verifier).not.toBe(second.verifier)
  })
})

describe('authorizationUrl', () => {
  it('carries the code flow, the S256 challenge and the state', () => {
    const url = new URL(authorizationUrl(CONFIG, 'st-1', 'ch-1'))
    expect(url.pathname).toBe('/realms/my-market/protocol/openid-connect/auth')
    expect(url.searchParams.get('response_type')).toBe('code')
    expect(url.searchParams.get('client_id')).toBe('commerce-edge')
    expect(url.searchParams.get('redirect_uri')).toBe(CONFIG.redirectUri)
    expect(url.searchParams.get('scope')).toBe('openid profile email')
    expect(url.searchParams.get('code_challenge')).toBe('ch-1')
    expect(url.searchParams.get('code_challenge_method')).toBe('S256')
    expect(url.searchParams.get('state')).toBe('st-1')
  })
})

describe('beginLogin', () => {
  it('keeps the verifier and state for the callback and returns the URL to visit', async () => {
    const store = memoryStore()
    const url = new URL(await beginLogin(CONFIG, store))
    const saved = store.dump()

    expect(url.searchParams.get('state')).toBe(saved['my-market.oidc.state'])
    const verifier = saved['my-market.oidc.verifier']
    const digest = new Uint8Array(
      await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier)),
    )
    expect(url.searchParams.get('code_challenge')).toBe(b64url(digest))
  })
})

describe('registration', () => {
  it('is the registrations endpoint, which is the one that serves the sign-up form', () => {
    // `kc_action=register` on the authorize endpoint is accepted and ignored by
    // Keycloak 26.4.2: it answers with the ordinary login form, so a buyer who
    // pressed "register" is shown a sign-in they cannot complete. Verified
    // against a live 26.4.2 before this test was written.
    const url = new URL(registrationUrl(CONFIG, 'st-1', 'ch-1'))
    expect(url.pathname).toBe('/realms/my-market/protocol/openid-connect/registrations')
    expect(url.searchParams.has('kc_action')).toBe(false)
    // Everything else must match a login, or the code Keycloak returns is
    // redeemable by no one.
    expect(url.searchParams.get('response_type')).toBe('code')
    expect(url.searchParams.get('code_challenge')).toBe('ch-1')
    expect(url.searchParams.get('code_challenge_method')).toBe('S256')
    expect(url.searchParams.get('state')).toBe('st-1')
    expect(url.searchParams.get('redirect_uri')).toBe(CONFIG.redirectUri)
  })

  it('keeps a handshake the same callback can redeem, so a new account is signed in on return', async () => {
    const store = memoryStore()
    const url = new URL(await beginRegistration(CONFIG, store))
    const state = url.searchParams.get('state')!
    const verifier = store.dump()['my-market.oidc.verifier']
    const { impl, forms } = tokenEndpoint({ access_token: 'at', expires_in: 300 })

    const tokens = await completeLogin(
      CONFIG,
      `http://127.0.0.1:5173/callback?code=c&state=${state}`,
      store,
      impl,
    )

    expect(tokens.accessToken).toBe('at')
    expect(forms[0].get('code_verifier')).toBe(verifier)
  })
})

describe('completeLogin', () => {
  it('refuses a callback whose state is not the one this tab started', async () => {
    const store = memoryStore()
    await beginLogin(CONFIG, store)
    const { impl, forms } = tokenEndpoint({ access_token: 'a', expires_in: 300 })

    await expect(
      completeLogin(CONFIG, 'http://127.0.0.1:5173/callback?code=c&state=forged', store, impl),
    ).rejects.toThrow(/state/)
    // The code must not be redeemed on a callback the page cannot vouch for.
    expect(forms).toHaveLength(0)
  })

  it('exchanges the code with the stored verifier and returns an absolute expiry', async () => {
    const store = memoryStore()
    const url = new URL(await beginLogin(CONFIG, store))
    const state = url.searchParams.get('state')!
    // Read before the exchange: a completed login clears the handshake, so the
    // verifier must not outlive the one redemption it was minted for.
    const verifier = store.dump()['my-market.oidc.verifier']
    const { impl, forms } = tokenEndpoint({
      access_token: 'at',
      refresh_token: 'rt',
      id_token: 'it',
      expires_in: 300,
    })

    const before = Date.now()
    const tokens = await completeLogin(
      CONFIG,
      `http://127.0.0.1:5173/callback?code=the-code&state=${state}`,
      store,
      impl,
    )

    expect(tokens.accessToken).toBe('at')
    expect(tokens.refreshToken).toBe('rt')
    expect(tokens.expiresAt).toBeGreaterThanOrEqual(before + 300_000)
    expect(forms[0].get('grant_type')).toBe('authorization_code')
    expect(forms[0].get('code')).toBe('the-code')
    expect(forms[0].get('code_verifier')).toBe(verifier)
    expect(forms[0].get('client_id')).toBe('commerce-edge')
  })

  it('surfaces the identity provider’s reason instead of a bare status', async () => {
    const store = memoryStore()
    const url = new URL(await beginLogin(CONFIG, store))
    const state = url.searchParams.get('state')!
    const { impl } = tokenEndpoint(
      { error: 'invalid_grant', error_description: 'Code not valid' },
      400,
    )

    await expect(
      completeLogin(CONFIG, `http://127.0.0.1:5173/callback?code=c&state=${state}`, store, impl),
    ).rejects.toThrow('Code not valid')
  })

  it('reports an authorize refusal the provider sent as a query parameter', async () => {
    const store = memoryStore()
    const url = new URL(await beginLogin(CONFIG, store))
    const state = url.searchParams.get('state')!
    const { impl } = tokenEndpoint({})

    await expect(
      completeLogin(
        CONFIG,
        `http://127.0.0.1:5173/callback?error=access_denied&error_description=User+refused&state=${state}`,
        store,
        impl,
      ),
    ).rejects.toThrow('User refused')
  })
})

describe('refreshTokens', () => {
  it('exchanges the refresh token for a new access token', async () => {
    const { impl, forms } = tokenEndpoint({ access_token: 'at2', expires_in: 60 })
    const tokens = await refreshTokens(CONFIG, 'rt', impl)
    expect(tokens.accessToken).toBe('at2')
    expect(forms[0].get('grant_type')).toBe('refresh_token')
    expect(forms[0].get('refresh_token')).toBe('rt')
  })

  it('keeps the old refresh token when the provider does not rotate it', async () => {
    const { impl } = tokenEndpoint({ access_token: 'at2', expires_in: 60 })
    expect((await refreshTokens(CONFIG, 'rt', impl)).refreshToken).toBe('rt')
  })
})

describe('isExpired', () => {
  it('treats a token inside the skew as already gone, so a request never leaves with a dead bearer', () => {
    const tokens = { accessToken: 'a', refreshToken: null, idToken: null, expiresAt: 10_000 }
    expect(isExpired(tokens, 9_000, 2_000)).toBe(true)
    expect(isExpired(tokens, 5_000, 2_000)).toBe(false)
  })
})

describe('logoutUrl', () => {
  it('ends the provider session and returns to the app', () => {
    const url = new URL(logoutUrl(CONFIG, 'it'))
    expect(url.pathname).toBe('/realms/my-market/protocol/openid-connect/logout')
    expect(url.searchParams.get('id_token_hint')).toBe('it')
    expect(url.searchParams.get('post_logout_redirect_uri')).toBe(CONFIG.redirectUri)
  })
})

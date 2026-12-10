import { describe, expect, it } from 'vitest'
import { bootSession } from './app-session'
import type { KeyValueStore } from './oidc'

/**
 * Boot is where a build's configuration turns into a session, and where a
 * missing configuration must stay visibly missing.
 *
 * <p>The failure this guards is a page that looks signed in because it was
 * configured with an empty issuer and something defaulted it.
 */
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

const answer = (body: Record<string, unknown>, status = 200) =>
  (async () =>
    new Response(JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json' },
    })) as unknown as typeof fetch

const ISSUER = 'http://127.0.0.1:8080/realms/my-market'

describe('bootSession', () => {
  it('reports a build with no issuer as unconfigured, and signs nobody in', async () => {
    const app = bootSession({}, memoryStore(), answer({}))
    expect(app.configured).toBe(false)
    // No navigation and no callback redemption: there is nowhere to go.
    await app.signIn()
    await expect(app.resume('http://127.0.0.1:5173/callback?code=c&state=s')).resolves.toBeNull()
    expect(app.session.isSignedIn()).toBe(false)
  })

  it('signs in from a callback when an issuer is configured', async () => {
    const store = memoryStore()
    const app = bootSession({ VITE_OIDC_ISSUER: ISSUER }, store, answer({
      access_token: 'at',
      expires_in: 300,
    }))
    expect(app.configured).toBe(true)

    // The handshake a redirect would have left in session storage.
    await app.session.beginLogin(() => {})
    const state = store.get('my-market.oidc.state')!

    await expect(
      app.resume(`http://127.0.0.1:5173/callback?code=c&state=${state}`),
    ).resolves.toBeNull()

    expect(app.session.accessToken()).toBe('at')
  })

  it('returns the provider’s refusal as a message instead of a signed-in page', async () => {
    const store = memoryStore()
    const app = bootSession(
      { VITE_OIDC_ISSUER: ISSUER },
      store,
      answer({ error: 'invalid_grant', error_description: 'Code not valid' }, 400),
    )
    await app.session.beginLogin(() => {})
    const state = store.get('my-market.oidc.state')!

    const message = await app.resume(`http://127.0.0.1:5173/callback?code=c&state=${state}`)

    expect(message).toBe('Code not valid')
    expect(app.session.isSignedIn()).toBe(false)
  })

  it('offers registration only when the deployment says the realm accepts it', () => {
    // Both builds have an issuer; only one talks to a realm with
    // registrationAllowed. The flag is the deployment's, so it cannot be
    // inferred from the build.
    const open = bootSession({ VITE_OIDC_ISSUER: ISSUER, VITE_OIDC_REGISTRATION: 'on' }, memoryStore(), answer({}))
    const closed = bootSession({ VITE_OIDC_ISSUER: ISSUER }, memoryStore(), answer({}))
    expect(open.registrationOpen).toBe(true)
    expect(closed.registrationOpen).toBe(false)
  })

  it('never offers registration from a build with no provider, whatever the flag says', () => {
    const app = bootSession({ VITE_OIDC_REGISTRATION: 'on' }, memoryStore(), answer({}))
    expect(app.registrationOpen).toBe(false)
  })
})

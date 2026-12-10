/**
 * The OIDC authorization-code client, with PKCE.
 *
 * <p>The realm disables the password grant for the browser client, so this is
 * the only way a page obtains a bearer: redirect to the provider, come back
 * with a code, redeem it with the verifier the page kept. Nothing here reads a
 * password or a token out of a form.
 *
 * <p>PKCE is not optional for a public client. There is no client secret to
 * send — the page is the client, and anyone can read its source — so the code
 * challenge is what binds the code to the tab that asked for it. `state` is the
 * other half: it proves the callback is one this tab started, not a code an
 * attacker planted in a link.
 *
 * <p>Tokens live in memory, in this module's caller. A token in `localStorage`
 * is readable by any script that gets injected into the page; the browser flow
 * already gave the provider an SSO session, so a reload can silently repeat the
 * authorize call instead.
 */

/** Where the app is, as far as the identity provider is concerned. */
export interface OidcConfig {
  /** The realm issuer, e.g. `http://127.0.0.1:8080/realms/my-market`. */
  issuer: string
  /** The public client the page authenticates as. */
  clientId: string
  /** Where the provider sends the browser back; must be registered on the client. */
  redirectUri: string
  /** Requested scopes. `openid` is required; the rest is the realm's. */
  scope: string
}

/** The subset of Web Storage the login handshake needs. */
export interface KeyValueStore {
  get(key: string): string | null
  set(key: string, value: string): void
  remove(key: string): void
}

/** A bearer and the refresh token that can replace it. */
export interface Tokens {
  accessToken: string
  refreshToken: string | null
  idToken: string | null
  /** Absolute epoch milliseconds; a duration would expire the moment it is stored. */
  expiresAt: number
}

/**
 * A Web Storage as the handshake's store.
 *
 * <p>`sessionStorage` already does the job, but under `getItem`/`setItem`/
 * `removeItem`; wrapping it here keeps the handshake's interface small and
 * means a test can pass a plain object.
 */
export function webStorage(storage: Storage): KeyValueStore {
  return {
    get: (key) => storage.getItem(key),
    set: (key, value) => storage.setItem(key, value),
    remove: (key) => storage.removeItem(key),
  }
}

/** The keys the handshake keeps across the redirect. */
export const STATE_KEY = 'my-market.oidc.state'
export const VERIFIER_KEY = 'my-market.oidc.verifier'

function b64url(bytes: Uint8Array): string {
  let binary = ''
  for (const byte of bytes) {
    binary += String.fromCharCode(byte)
  }
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

function randomToken(bytes: number): string {
  const buffer = new Uint8Array(bytes)
  crypto.getRandomValues(buffer)
  return b64url(buffer)
}

/**
 * A fresh verifier and its S256 challenge.
 *
 * <p>32 random bytes is 43 base64url characters, the RFC 7636 minimum, and a
 * new pair every call — two logins that shared a verifier would make one tab's
 * code redeemable in the other.
 */
export async function pkcePair(): Promise<{ verifier: string; challenge: string }> {
  const verifier = randomToken(32)
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier))
  return { verifier, challenge: b64url(new Uint8Array(digest)) }
}

/** The provider's authorize endpoint, with this login's challenge and state. */
export function authorizationUrl(config: OidcConfig, state: string, challenge: string): string {
  return authorizeUrl(config, state, challenge)
}

/**
 * The provider's registration page, carrying the same handshake as a login.
 *
 * <p>Keycloak serves registration at its own endpoint, not by decorating the
 * authorize call. The `kc_action=register` parameter that older versions
 * accepted is accepted and ignored by 26.4.2: it answers with the ordinary
 * login form, so a buyer who pressed "register" is shown a sign-in they cannot
 * complete. The `registrations` endpoint is the one that renders the sign-up
 * form — verified against 26.4.2 by driving the flow and checking the page.
 *
 * <p>The browser still comes back with a code, and the page redeems it exactly
 * as it would after a login. So a registered buyer is signed in on return, and
 * there is no second callback to serve.
 *
 * <p>It is only reachable when the realm allows registration
 * (`registrationAllowed`). With it off Keycloak answers the ordinary login
 * page, which is a dead end rather than an error — so the gate only offers the
 * link when a deployment says registration is open.
 */
export function registrationUrl(config: OidcConfig, state: string, challenge: string): string {
  return authorizeUrl(config, state, challenge, 'registrations')
}

function authorizeUrl(
  config: OidcConfig,
  state: string,
  challenge: string,
  endpoint = 'auth',
): string {
  const url = new URL(`${config.issuer.replace(/\/+$/, '')}/protocol/openid-connect/${endpoint}`)
  url.searchParams.set('response_type', 'code')
  url.searchParams.set('client_id', config.clientId)
  url.searchParams.set('redirect_uri', config.redirectUri)
  url.searchParams.set('scope', config.scope)
  url.searchParams.set('state', state)
  url.searchParams.set('code_challenge', challenge)
  url.searchParams.set('code_challenge_method', 'S256')
  return url.toString()
}

/**
 * Starts a login: keeps the verifier and state, and returns the URL to visit.
 *
 * <p>Both values are stored before the redirect because the page that redeems
 * the code is a fresh document — nothing in memory survives it.
 */
export async function beginLogin(config: OidcConfig, store: KeyValueStore): Promise<string> {
  const { verifier, state, url } = await startHandshake(config, authorizationUrl)
  store.set(VERIFIER_KEY, verifier)
  store.set(STATE_KEY, state)
  return url
}

/**
 * Starts a registration, with the same handshake a login keeps.
 *
 * <p>Registration ends at the same callback as a login: Keycloak returns a
 * code, and the page redeems it. Sharing the handshake is what makes that work
 * — a separate state or verifier would be a second callback path to build and
 * get wrong.
 */
export async function beginRegistration(
  config: OidcConfig,
  store: KeyValueStore,
): Promise<string> {
  const { verifier, state, url } = await startHandshake(config, registrationUrl)
  store.set(VERIFIER_KEY, verifier)
  store.set(STATE_KEY, state)
  return url
}

async function startHandshake(
  config: OidcConfig,
  build: (config: OidcConfig, state: string, challenge: string) => string,
): Promise<{ verifier: string; state: string; url: string }> {
  const { verifier, challenge } = await pkcePair()
  const state = randomToken(16)
  return { verifier, state, url: build(config, state, challenge) }
}

function clearHandshake(store: KeyValueStore): void {
  store.remove(VERIFIER_KEY)
  store.remove(STATE_KEY)
}

/** The token endpoint's error, as the provider wrote it, or the status line. */
async function exchangeError(response: Response): Promise<Error> {
  try {
    const body = await response.json()
    const detail = body?.error_description ?? body?.error
    if (typeof detail === 'string' && detail !== '') {
      return new Error(detail)
    }
  } catch {
    // A non-JSON error body keeps the status line as the message.
  }
  return new Error(`token endpoint → ${response.status}`)
}

function toTokens(body: Record<string, unknown>, previousRefresh: string | null): Tokens {
  const accessToken = body.access_token
  if (typeof accessToken !== 'string' || accessToken === '') {
    throw new Error('token endpoint returned no access token')
  }
  const expiresIn = Number(body.expires_in ?? 0)
  return {
    accessToken,
    // A provider that does not rotate the refresh token omits it from the
    // response; keeping the old one is what lets the session outlive the bearer.
    refreshToken:
      typeof body.refresh_token === 'string' && body.refresh_token !== ''
        ? body.refresh_token
        : previousRefresh,
    idToken: typeof body.id_token === 'string' ? body.id_token : null,
    expiresAt: Date.now() + (Number.isFinite(expiresIn) ? expiresIn : 0) * 1000,
  }
}

async function postToken(
  config: OidcConfig,
  form: URLSearchParams,
  doFetch: typeof fetch,
): Promise<Response> {
  return doFetch(`${config.issuer.replace(/\/+$/, '')}/protocol/openid-connect/token`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    body: form.toString(),
  })
}

/**
 * Redeems the callback's code for tokens.
 *
 * <p>The callback is untrusted input: it arrived in the address bar, so anyone
 * could have written it. It is checked against the state this tab stored before
 * the redirect, and the code is not sent to the provider unless that matches.
 */
export async function completeLogin(
  config: OidcConfig,
  callbackUrl: string,
  store: KeyValueStore,
  doFetch: typeof fetch = fetch,
): Promise<Tokens> {
  const params = new URL(callbackUrl).searchParams
  const expectedState = store.get(STATE_KEY)
  const verifier = store.get(VERIFIER_KEY)
  const state = params.get('state')
  clearHandshake(store)

  if (!expectedState || !verifier || state !== expectedState) {
    throw new Error('登录回调的 state 与本页发起的不一致，已拒绝')
  }

  const refusal = params.get('error')
  if (refusal) {
    throw new Error(params.get('error_description') ?? refusal)
  }

  const code = params.get('code')
  if (!code) {
    throw new Error('登录回调没有携带授权码')
  }

  const response = await postToken(
    config,
    new URLSearchParams({
      grant_type: 'authorization_code',
      client_id: config.clientId,
      code,
      redirect_uri: config.redirectUri,
      code_verifier: verifier,
    }),
    doFetch,
  )
  if (!response.ok) {
    throw await exchangeError(response)
  }
  return toTokens(await response.json(), null)
}

/** Replaces an expired bearer using the refresh token. */
export async function refreshTokens(
  config: OidcConfig,
  refreshToken: string,
  doFetch: typeof fetch = fetch,
): Promise<Tokens> {
  const response = await postToken(
    config,
    new URLSearchParams({
      grant_type: 'refresh_token',
      client_id: config.clientId,
      refresh_token: refreshToken,
    }),
    doFetch,
  )
  if (!response.ok) {
    throw await exchangeError(response)
  }
  return toTokens(await response.json(), refreshToken)
}

/**
 * Whether a bearer should be replaced before it is used.
 *
 * <p>The skew is the point: a request that leaves with a token good for another
 * second arrives after it expired, and the server answers 401 for a reason the
 * page cannot distinguish from a revoked session.
 */
export function isExpired(tokens: Tokens, now: number, skewMs: number): boolean {
  return tokens.expiresAt - skewMs <= now
}

/** The provider's logout endpoint, so signing out ends the SSO session too. */
export function logoutUrl(config: OidcConfig, idToken: string | null): string {
  const url = new URL(`${config.issuer.replace(/\/+$/, '')}/protocol/openid-connect/logout`)
  if (idToken) {
    url.searchParams.set('id_token_hint', idToken)
  }
  url.searchParams.set('post_logout_redirect_uri', config.redirectUri)
  return url.toString()
}

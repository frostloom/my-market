import {
  beginLogin,
  beginRegistration,
  completeLogin,
  isExpired,
  logoutUrl,
  refreshTokens,
  type KeyValueStore,
  type OidcConfig,
  type Tokens,
} from './oidc'

export type { KeyValueStore, OidcConfig, Tokens } from './oidc'

/**
 * The signed-in session: where the bearer lives and when it is replaced.
 *
 * <p>Three apps boot from this one class, so "is the caller signed in" and
 * "what does a request carry" have one answer. The tokens stay in memory; the
 * only thing that survives a reload is the provider's own SSO cookie, which the
 * next authorize call reuses silently.
 *
 * <p>The transport is told about the session through {@link installTokenProvider}
 * rather than each app threading a token through its typed client. There is one
 * place that decides whether a request is authenticated, which is the same
 * reason the HTTP layer itself is shared.
 */

/** How long before expiry a bearer is considered unusable. */
const EXPIRY_SKEW_MS = 30_000

/** The subset of `window.location` a login redirect touches. */
export interface LocationLike {
  href: string
}

/** How the app leaves the page for the provider. */
export type Navigate = (url: string) => void

function defaultNavigate(url: string): void {
  window.location.assign(url)
}

export class Session {
  private readonly config: OidcConfig
  private readonly store: KeyValueStore
  private readonly doFetch: typeof fetch
  private tokens: Tokens | null = null

  constructor(config: OidcConfig, store: KeyValueStore, doFetch: typeof fetch = fetch) {
    this.config = config
    this.store = store
    this.doFetch = doFetch
  }

  /**
   * Sends the browser to the provider.
   *
   * <p>Callers on the production entry point navigate away; the callback page
   * is what completes the login.
   */
  async beginLogin(navigate: Navigate = defaultNavigate): Promise<void> {
    navigate(await beginLogin(this.config, this.store))
  }

  /**
   * Sends the browser to the provider's registration page.
   *
   * <p>The return trip is the login callback: Keycloak's registrations endpoint
   * takes the same PKCE and state as an authorize call, so the page comes back
   * with a code and {@link resume} signs the new account in. The endpoint is
   * not the authorize call with a flag — see `registrationUrl` in `oidc.ts` for
   * why that form does not work on 26.4.2.
   */
  async beginRegistration(navigate: Navigate = defaultNavigate): Promise<void> {
    navigate(await beginRegistration(this.config, this.store))
  }

  /**
   * Redeems a callback URL.
   *
   * <p>Called from the page the provider redirected to. A URL that is not a
   * callback (the app's ordinary page) is a no-op, so the entry point can call
   * this on every boot.
   */
  async resume(callbackUrl: string = window.location.href): Promise<void> {
    const params = new URL(callbackUrl).searchParams
    if (!params.has('code') && !params.has('error')) {
      return
    }
    this.tokens = await completeLogin(this.config, callbackUrl, this.store, this.doFetch)
  }

  isSignedIn(): boolean {
    return this.tokens !== null
  }

  /** The bearer to send, or null. Does not refresh; see {@link accessTokenWithRefresh}. */
  accessToken(): string | null {
    return this.tokens?.accessToken ?? null
  }

  /**
   * A bearer good for at least the skew, refreshing first when it is not.
   *
   * <p>A refresh that fails means the session is over — the refresh token was
   * revoked or expired — so it is dropped rather than retried on every request.
   */
  async accessTokenWithRefresh(doFetch: typeof fetch = this.doFetch): Promise<string | null> {
    if (!this.tokens) {
      return null
    }
    if (!isExpired(this.tokens, Date.now(), EXPIRY_SKEW_MS)) {
      return this.tokens.accessToken
    }
    if (!this.tokens.refreshToken) {
      this.tokens = null
      return null
    }
    try {
      this.tokens = await refreshTokens(this.config, this.tokens.refreshToken, doFetch)
      return this.tokens.accessToken
    } catch {
      this.tokens = null
      return null
    }
  }

  /** Ends the provider's SSO session and this one. */
  signOut(navigate: Navigate = defaultNavigate): void {
    const idToken = this.tokens?.idToken ?? null
    this.tokens = null
    navigate(logoutUrl(this.config, idToken))
  }

  /** Seeds tokens directly. Test-only: production tokens come from the flow. */
  useTokensForTest(tokens: Tokens): void {
    this.tokens = tokens
  }
}

let provider: (() => string | null) | null = null

/**
 * Points the shared transport at this session's bearer.
 *
 * <p>The transport reads the token at send time rather than receiving it as an
 * argument, because the typed clients are built once and every one of them
 * would otherwise need a token threaded through it.
 */
export function installTokenProvider(session: Session): void {
  provider = () => session.accessToken()
}

/** Removes the provider. Test-only; production installs it once at boot. */
export function uninstallTokenProvider(): void {
  provider = null
}

/** The bearer the shared transport should attach, if any. */
export function currentAccessToken(): string | null {
  return provider ? provider() : null
}

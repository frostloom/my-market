import { Session, installTokenProvider } from './session'
import { webStorage } from './oidc'
import type { KeyValueStore, OidcConfig, Tokens } from './oidc'

/**
 * Boots the app's signed-in session from build configuration.
 *
 * <p>All three frontends do the same three things at startup: build the
 * provider config from their environment, install the session as the transport's
 * token source, and redeem a callback if the page was reached by a redirect.
 * Doing that here keeps one answer to "how does this page sign in" instead of
 * three that drift — the same reason the HTTP layer is shared.
 *
 * <p>Issuer, client and redirect are deployment configuration, not source: a
 * build that hardcoded `127.0.0.1` would ship a page that only works on the
 * machine that built it.
 *
 * <p>With no issuer configured the app still boots — the screens that need a
 * bearer show the server's 401 rather than a blank page — but nothing is signed
 * in. A missing configuration must not look like a working login.
 */
export interface SessionEnv {
  /** The API's origin. Empty means same origin, behind the production proxy. */
  VITE_API_BASE_URL?: string
  VITE_OIDC_ISSUER?: string
  VITE_OIDC_CLIENT_ID?: string
  VITE_OIDC_REDIRECT_URI?: string
  VITE_OIDC_SCOPE?: string
  /**
   * Whether the provider accepts self-registration.
   *
   * <p>A deployment fact, not a build fact: the same image runs against a realm
   * with registration open and one with it closed. Offering the link against a
   * closed realm lands the buyer on the ordinary login page with no
   * explanation, so the gate only shows it when the deployment says so.
   */
  VITE_OIDC_REGISTRATION?: string
}

export interface AppSession {
  session: Session
  /** Whether this build can sign anyone in at all. */
  configured: boolean
  /** Whether the provider lets a new buyer create an account. */
  registrationOpen: boolean
  /**
   * Redeems a provider callback; resolves to an error message, or null.
   *
   * <p>Default is the page's own URL, which is where the provider redirected.
   */
  resume(callbackUrl?: string): Promise<string | null>
  /** Sends the browser to the provider. No-op when unconfigured. */
  signIn(): Promise<void>
  /** Sends the browser to the provider's registration page. */
  register(): Promise<void>
  /** Ends the provider session and this one. */
  signOut(): void
  /** Seeds tokens. Test-only. */
  useTokensForTest(tokens: Tokens): void
}

/** The page's origin, when there is a page. */
function currentOrigin(): string {
  return typeof window === 'undefined' ? '' : window.location.origin
}

/** The page's own URL, when there is a page. */
function currentUrl(): string {
  return typeof window === 'undefined' ? '' : window.location.href
}

export function bootSession(
  env: SessionEnv,
  store: KeyValueStore = webStorage(window.sessionStorage),
  doFetch: typeof fetch = fetch,
): AppSession {
  const config: OidcConfig = {
    issuer: env.VITE_OIDC_ISSUER ?? '',
    clientId: env.VITE_OIDC_CLIENT_ID ?? 'commerce-edge',
    // The page's own root: every app mounts there, and a dedicated callback
    // document would be a second entry point to build, serve and keep in sync.
    redirectUri: env.VITE_OIDC_REDIRECT_URI ?? `${currentOrigin()}/`,
    scope: env.VITE_OIDC_SCOPE ?? 'openid profile email',
  }
  const session = new Session(config, store, doFetch)
  installTokenProvider(session)

  return {
    session,
    configured: config.issuer !== '',
    registrationOpen: config.issuer !== '' && env.VITE_OIDC_REGISTRATION === 'on',
    async resume(callbackUrl: string = currentUrl()) {
      if (config.issuer === '' || callbackUrl === '') {
        return null
      }
      try {
        await session.resume(callbackUrl)
        return null
      } catch (failure) {
        // The browser is already back on the app; a swallowed failure would
        // look like a signed-out page with no explanation.
        return failure instanceof Error ? failure.message : '登录失败'
      }
    },
    async signIn() {
      if (config.issuer === '') {
        return
      }
      await session.beginLogin()
    },
    async register() {
      if (config.issuer === '') {
        return
      }
      await session.beginRegistration()
    },
    signOut() {
      session.signOut()
    },
    useTokensForTest(tokens: Tokens) {
      session.useTokensForTest(tokens)
    },
  }
}

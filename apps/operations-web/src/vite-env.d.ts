/// <reference types="vite/client" />

/**
 * The build's configuration, as the app reads it.
 *
 * <p>Declared rather than inferred: `import.meta.env` is untyped, and a typo in
 * a variable name would otherwise compile and silently ship an app that talks to
 * the wrong origin — or to no identity provider at all.
 */
interface ImportMetaEnv {
  /** The API's origin. Empty means same origin, behind the production proxy. */
  readonly VITE_API_BASE_URL?: string
  /** The OIDC realm URL the browser can reach. Empty disables login. */
  readonly VITE_OIDC_ISSUER?: string
  /** The public client this page authenticates as. */
  readonly VITE_OIDC_CLIENT_ID?: string
  /** The callback registered on that client. */
  readonly VITE_OIDC_REDIRECT_URI?: string
  /** Requested scopes; `openid` is required. */
  readonly VITE_OIDC_SCOPE?: string
  /** `on` when the realm accepts self-registration; anything else hides the link. */
  readonly VITE_OIDC_REGISTRATION?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}

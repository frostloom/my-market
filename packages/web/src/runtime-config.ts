import type { SessionEnv } from './app-session'

/**
 * Deployment configuration, read at load rather than baked at build.
 *
 * <p>`import.meta.env` is inlined by Vite at build time, so a page built for
 * `127.0.0.1:8080` can never be deployed anywhere else without a rebuild — and
 * a container image that must be rebuilt per environment is an image that is
 * not really deployable. The image instead ships a `/config.js` that its
 * entrypoint writes from the container's environment, and the page reads that
 * before booting.
 *
 * <p>The file is a script rather than JSON so it is read before the app's module
 * graph runs: a JSON fetch would resolve after the entry point had already
 * built its session.
 */

/** The values a deployment may set, and the page reads. */
const CONFIG_KEYS = [
  'VITE_API_BASE_URL',
  'VITE_OIDC_ISSUER',
  'VITE_OIDC_CLIENT_ID',
  'VITE_OIDC_REDIRECT_URI',
  'VITE_OIDC_SCOPE',
  'VITE_OIDC_REGISTRATION',
] as const

/** The global the deployment's `config.js` writes. */
export const RUNTIME_CONFIG_GLOBAL = '__MY_MARKET_CONFIG__'

/**
 * The configuration a page should boot with.
 *
 * <p>An override wins over the build-time value, except when it is empty: a
 * deployment that leaves a variable unset writes `""`, and letting that blank a
 * working build value would turn a missing setting into a broken page. Keys the
 * page does not read are dropped rather than passed through — a config file is
 * not a way to smuggle values into the app.
 */
export function resolveRuntimeConfig(
  built: Partial<SessionEnv> | undefined,
  runtime: Partial<SessionEnv> | undefined,
): SessionEnv {
  const resolved: Record<string, string> = {}
  for (const key of CONFIG_KEYS) {
    const fromBuild = built?.[key]
    const fromRuntime = runtime?.[key]
    const value =
      typeof fromRuntime === 'string' && fromRuntime !== '' ? fromRuntime : fromBuild
    if (typeof value === 'string' && value !== '') {
      resolved[key] = value
    }
  }
  return resolved as SessionEnv
}

/** The deployed overrides, when the page's `config.js` wrote any. */
export function deployedConfig(): Partial<SessionEnv> | undefined {
  const value = (globalThis as Record<string, unknown>)[RUNTIME_CONFIG_GLOBAL]
  return typeof value === 'object' && value !== null ? (value as Partial<SessionEnv>) : undefined
}

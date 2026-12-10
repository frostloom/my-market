import { createApp, h } from 'vue'
import App from './App.vue'
import { MerchantApi } from './shared/api'
import { LoginGate, bootSession, deployedConfig, resolveRuntimeConfig } from '@my-market/web'
import '@my-market/web/theme.css'

/**
 * The merchant console entry point.
 *
 * <p>The API origin is build configuration; empty means same origin, and the
 * dev server proxies /api. The client is built once here and handed to every
 * screen, so there is one place that resolves the base URL.
 *
 * <p>The console sits behind {@link LoginGate}: it reads the caller's shops on
 * mount, and a merchant without a session would be shown "no shops" rather than
 * "not signed in" — the two mean very different things to the person reading it.
 */
// Build-time values, overridden by whatever the deployment's /config.js wrote:
// the same image has to boot in every environment without a rebuild.
const config = resolveRuntimeConfig(import.meta.env, deployedConfig())
const session = bootSession(config)
const api = new MerchantApi(config.VITE_API_BASE_URL ?? '')

/**
 * Mounts the page after the provider callback has been redeemed.
 *
 * <p>A top-level `await` would be simpler, but the build targets ES2020, where
 * it is a syntax error. The callback is redeemed before the first render so a
 * returning login lands on the page rather than flashing the login button.
 */
async function boot() {
  const resumeError = await session.resume()
  createApp({
    render: () => h(LoginGate, { app: session, resumeError }, { default: () => h(App, { api }) }),
  }).mount('#app')
}

void boot()

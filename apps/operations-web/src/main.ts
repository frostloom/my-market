import { createApp, h } from 'vue'
import App from './App.vue'
import { OperationsApi } from './shared/api'
import { LoginGate, bootSession, deployedConfig, resolveRuntimeConfig } from '@my-market/web'
import '@my-market/web/theme.css'

/**
 * The operations entry point.
 *
 * <p>The API origin is build configuration; empty means same origin, and the
 * dev server proxies /api when it is not set. The client is built once here and
 * handed to every screen, so there is one place that resolves the base URL.
 *
 * <p>The console sits behind {@link LoginGate}: its queues read the API on
 * mount, and an operator without a session would be told the queue is clear
 * rather than that they are not signed in. The realm requires TOTP for the
 * operator roles, so the login is a real multi-factor one — the gate only
 * starts it.
 */
// Build-time values, overridden by whatever the deployment's /config.js wrote:
// the same image has to boot in every environment without a rebuild.
const config = resolveRuntimeConfig(import.meta.env, deployedConfig())
const session = bootSession(config)
const api = new OperationsApi(config.VITE_API_BASE_URL ?? '')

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

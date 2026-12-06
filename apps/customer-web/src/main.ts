import { createApp, h } from 'vue'
import CheckoutFlow from './checkout/CheckoutFlow.vue'
import { ApiClient } from './shared/api'

/**
 * The customer entry point: the checkout vertical, mounted with the real HTTP
 * client. The operation id is generated once per page load so a retried click
 * is the same command; a reload is a new intent.
 */
const operationId = crypto.randomUUID()

// The API origin is build configuration: empty means same origin (a reverse
// proxy in production), and the dev server proxies /api when it is not set.
const api = new ApiClient(import.meta.env.VITE_API_BASE_URL ?? '')

createApp({
  render: () => h(CheckoutFlow, { api, operationId: () => operationId }),
}).mount('#app')

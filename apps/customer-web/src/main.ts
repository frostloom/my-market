import { createApp, h } from 'vue'
import CheckoutFlow from './checkout/CheckoutFlow.vue'
import { ApiClient } from './shared/api'

/**
 * The customer entry point: the checkout vertical, mounted with the real HTTP
 * client. The operation id is generated once per page load so a retried click
 * is the same command; a reload is a new intent.
 */
const operationId = crypto.randomUUID()

createApp({
  render: () => h(CheckoutFlow, { api: new ApiClient(), operationId: () => operationId }),
}).mount('#app')

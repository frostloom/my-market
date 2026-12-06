import { createApp, h } from 'vue'
import MerchantConsole from './merchant/MerchantConsole.vue'
import { OperationsApi } from './shared/api'

/**
 * The operations entry point: the merchant console, mounted with the real
 * client. The API origin is build configuration; empty means same origin, and
 * the dev server proxies /api when it is not set.
 */
const api = new OperationsApi(import.meta.env.VITE_API_BASE_URL ?? '')

createApp({
  render: () => h(MerchantConsole, { api }),
}).mount('#app')

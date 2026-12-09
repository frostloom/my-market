import { createApp, h } from 'vue'
import App from './App.vue'
import { MerchantApi } from './shared/api'
import './shared/theme.css'

/**
 * The merchant console entry point.
 *
 * <p>The API origin is build configuration; empty means same origin, and the
 * dev server proxies /api. The client is built once here and handed to every
 * screen, so there is one place that resolves the base URL.
 */
const api = new MerchantApi(import.meta.env.VITE_API_BASE_URL ?? '')

createApp({ render: () => h(App, { api }) }).mount('#app')

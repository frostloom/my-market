import { createApp, h } from 'vue'
import App from './App.vue'
import { OperationsApi } from './shared/api'
import './shared/theme.css'

/**
 * The operations entry point.
 *
 * <p>The API origin is build configuration; empty means same origin, and the
 * dev server proxies /api when it is not set. The client is built once here and
 * handed to every screen, so there is one place that resolves the base URL.
 */
const api = new OperationsApi(import.meta.env.VITE_API_BASE_URL ?? '')

createApp({ render: () => h(App, { api }) }).mount('#app')

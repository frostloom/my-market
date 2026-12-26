import { createApiClient, createCustomerApi } from '@my-market/web-api-client'
import { createTelemetry } from '@my-market/web-telemetry'

const baseURL = import.meta.env.VITE_API_BASE_URL || ''

export const apiClient = createApiClient({
  baseURL,
  onUnauthorized: () => window.dispatchEvent(new CustomEvent('my-market:unauthorized')),
})

export const api = createCustomerApi(apiClient)

export const telemetry = createTelemetry({
  endpoint: `${baseURL}/api/events`,
  getToken: () => null,
})

import { createApiClient, createOperationsApi } from '@my-market/web-api-client'

const baseURL = import.meta.env.VITE_API_BASE_URL || ''

export const apiClient = createApiClient({
  baseURL,
  onUnauthorized: () => window.dispatchEvent(new CustomEvent('my-market:unauthorized')),
})

export const api = createOperationsApi(apiClient)

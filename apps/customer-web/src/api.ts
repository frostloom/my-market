import { createApiClient, createCustomerApi } from '@my-market/web-api-client'
import { createOidcClient } from '@my-market/web-auth'
import { createTelemetry } from '@my-market/web-telemetry'

const issuer = import.meta.env.VITE_OIDC_ISSUER || 'http://127.0.0.1:8080/realms/my-market'
const clientId = import.meta.env.VITE_OIDC_CLIENT_ID || 'commerce-edge'
const baseURL = import.meta.env.VITE_API_BASE_URL || ''

export const registrationEnabled = (import.meta.env.VITE_OIDC_REGISTRATION ?? 'on') !== 'off'

export const oidc = createOidcClient({
  issuer,
  clientId,
  redirectUri: `${window.location.origin}/auth/callback?app=buyer`,
  postLogoutRedirectUri: `${window.location.origin}/`,
})

export const apiClient = createApiClient({
  baseURL,
  getToken: () => oidc.getAccessToken(),
  onUnauthorized: () => window.dispatchEvent(new CustomEvent('my-market:unauthorized')),
})

export const api = createCustomerApi(apiClient)

export const telemetry = createTelemetry({
  endpoint: `${baseURL}/api/events`,
  getToken: () => oidc.getAccessToken(),
})

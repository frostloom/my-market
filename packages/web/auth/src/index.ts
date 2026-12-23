export interface OidcConfig {
  issuer: string
  clientId: string
  redirectUri: string
  postLogoutRedirectUri?: string
  scopes?: string
}

export interface OidcSession {
  accessToken: string
  refreshToken?: string
  idToken?: string
  expiresAt: number
  subject?: string
  roles: string[]
  claims?: Record<string, unknown>
}

export interface PendingLogin {
  verifier: string
  state: string
  returnTo: string
}

export interface OidcClientOptions {
  fetchImpl?: typeof fetch
  storage?: Storage
  now?: () => number
}

const SESSION_KEY = 'my-market.oidc.session'
const PENDING_KEY = 'my-market.oidc.pending'
const VERIFIER_CHARS = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~'

function base64Url(bytes: Uint8Array): string {
  let binary = ''
  for (const byte of bytes) binary += String.fromCharCode(byte)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')
}

export function randomString(length = 64): string {
  const bytes = new Uint8Array(length)
  crypto.getRandomValues(bytes)
  let output = ''
  for (const byte of bytes) output += VERIFIER_CHARS[byte % VERIFIER_CHARS.length]
  return output
}

export async function pkceChallenge(verifier: string): Promise<string> {
  if (!globalThis.crypto?.subtle) {
    throw new Error('当前环境不支持 Web Crypto，无法生成 PKCE 校验值')
  }
  const digest = await globalThis.crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier))
  return base64Url(new Uint8Array(digest))
}

function decodeJwtPayload(token?: string): Record<string, unknown> {
  if (!token) return {}
  const part = token.split('.')[1]
  if (!part) return {}
  try {
    const padded = part.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((part.length + 3) % 4)
    const binary = atob(padded)
    const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0))
    return JSON.parse(new TextDecoder().decode(bytes)) as Record<string, unknown>
  } catch {
    return {}
  }
}

function sessionFromTokens(payload: Record<string, unknown>, nowMs: number, previous?: OidcSession): OidcSession {
  const accessToken = String(payload.access_token ?? '')
  const accessClaims = decodeJwtPayload(accessToken)
  const idToken = typeof payload.id_token === 'string' ? payload.id_token : undefined
  const claims = { ...decodeJwtPayload(idToken), ...accessClaims }
  const realmAccess = accessClaims.realm_access as { roles?: unknown } | undefined
  const roles = Array.isArray(realmAccess?.roles)
    ? realmAccess.roles.filter((role): role is string => typeof role === 'string')
    : []
  const expiresIn = Number(payload.expires_in ?? 300)
  return {
    accessToken,
    refreshToken: typeof payload.refresh_token === 'string' ? payload.refresh_token : previous?.refreshToken,
    idToken: idToken ?? previous?.idToken,
    expiresAt: payload.expires_at ? Number(payload.expires_at) * 1000 : nowMs + expiresIn * 1000,
    subject: typeof accessClaims.sub === 'string' ? accessClaims.sub : undefined,
    roles,
    claims,
  }
}

export function tokenEndpoint(issuer: string): string {
  return `${issuer.replace(/\/$/, '')}/protocol/openid-connect/token`
}

export function createOidcClient(config: OidcConfig, options: OidcClientOptions = {}) {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const storage = options.storage ?? globalThis.localStorage
  const now = options.now ?? (() => Date.now())
  const issuer = config.issuer.replace(/\/$/, '')

  const startAuthorization = async (action: 'auth' | 'registrations', returnTo: string) => {
    const verifier = randomString(64)
    const state = randomString(32)
    const challenge = await pkceChallenge(verifier)
    storage.setItem(PENDING_KEY, JSON.stringify({ verifier, state, returnTo } satisfies PendingLogin))
    const params = new URLSearchParams({
      client_id: config.clientId,
      redirect_uri: config.redirectUri,
      response_type: 'code',
      scope: config.scopes ?? 'openid profile email',
      state,
      code_challenge: challenge,
      code_challenge_method: 'S256',
    })
    return `${issuer}/protocol/openid-connect/${action}?${params.toString()}`
  }

  const readPending = (): PendingLogin | null => {
    const raw = storage.getItem(PENDING_KEY)
    if (!raw) return null
    try {
      return JSON.parse(raw) as PendingLogin
    } catch {
      return null
    }
  }

  const readSession = (): OidcSession | null => {
    const raw = storage.getItem(SESSION_KEY)
    if (!raw) return null
    try {
      const parsed = JSON.parse(raw) as OidcSession
      return parsed && typeof parsed.accessToken === 'string' ? parsed : null
    } catch {
      return null
    }
  }

  const writeSession = (session: OidcSession) => {
    storage.setItem(SESSION_KEY, JSON.stringify(session))
  }

  const exchange = async (form: Record<string, string>, previous?: OidcSession) => {
    const response = await fetchImpl(tokenEndpoint(issuer), {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams({ client_id: config.clientId, ...form }).toString(),
    })
    const payload = (await response.json().catch(() => ({}))) as Record<string, unknown>
    if (!response.ok || typeof payload.access_token !== 'string') {
      throw new Error(typeof payload.error_description === 'string' ? payload.error_description : 'OIDC 登录失败')
    }
    const session = sessionFromTokens(payload, now(), previous)
    writeSession(session)
    return session
  }

  return {
    session: readSession,
    roles(): string[] {
      return readSession()?.roles ?? []
    },
    isAuthenticated(): boolean {
      return Boolean(readSession()?.accessToken)
    },
    async startLogin(returnTo = '/'): Promise<string> {
      return startAuthorization('auth', returnTo)
    },
    async startRegistration(returnTo = '/'): Promise<string> {
      return startAuthorization('registrations', returnTo)
    },
    async completeLogin(callbackUrl = globalThis.location?.href ?? ''): Promise<string> {
      const url = new URL(callbackUrl)
      const error = url.searchParams.get('error')
      if (error) throw new Error(url.searchParams.get('error_description') || error)
      const code = url.searchParams.get('code')
      const state = url.searchParams.get('state')
      const pending = readPending()
      if (!code || !state || !pending || state !== pending.state) {
        throw new Error('OIDC 回调状态无效，请重新登录')
      }
      try {
        await exchange({
          grant_type: 'authorization_code',
          code,
          redirect_uri: config.redirectUri,
          code_verifier: pending.verifier,
        })
      } finally {
        storage.removeItem(PENDING_KEY)
      }
      return pending.returnTo || '/'
    },
    async refresh(): Promise<OidcSession> {
      const session = readSession()
      if (!session?.refreshToken) throw new Error('没有可刷新的登录会话')
      return exchange({ grant_type: 'refresh_token', refresh_token: session.refreshToken }, session)
    },
    async getAccessToken(): Promise<string | null> {
      const session = readSession()
      if (!session) return null
      if (session.expiresAt > now() + 30_000) return session.accessToken
      try {
        return (await this.refresh()).accessToken
      } catch {
        storage.removeItem(SESSION_KEY)
        return null
      }
    },
    clearSession(): void {
      storage.removeItem(SESSION_KEY)
    },
    logout(): string {
      const session = readSession()
      storage.removeItem(SESSION_KEY)
      const params = new URLSearchParams({
        client_id: config.clientId,
        post_logout_redirect_uri: config.postLogoutRedirectUri ?? config.redirectUri,
      })
      if (session?.idToken) params.set('id_token_hint', session.idToken)
      return `${issuer}/protocol/openid-connect/logout?${params.toString()}`
    },
  }
}

export type OidcClient = ReturnType<typeof createOidcClient>

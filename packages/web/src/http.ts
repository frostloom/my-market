/**
 * The shared HTTP layer, used by both apps.
 *
 * <p>Plan 4 Task 7 Step 3 says the two frontends must not copy components, auth
 * or the API client. Before this module existed each app carried its own
 * `join`, `request` and `ApiError`, and the copies had already drifted: the
 * customer copy returns `undefined` for a 204, the operations copy tried to
 * parse the empty body and threw on a successful DELETE. One layer, one answer.
 *
 * <p>Nothing here knows about customers, merchants or products — it is the
 * transport only. Each app keeps its own typed client on top.
 */

import { currentAccessToken } from './session'

export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

/**
 * Joins a configured base URL with a path.
 *
 * <p>The base is deployment configuration: an operator may write it with a
 * trailing slash, and a request that produced `//api/cart` would 404.
 */
export function join(baseUrl: string, path: string): string {
  if (!baseUrl) {
    return path
  }
  return `${baseUrl.replace(/\/+$/, '')}${path}`
}

/** The error message the server sent, or a status line when it sent none. */
async function messageFrom(response: Response, path: string): Promise<string> {
  try {
    const body = await response.json()
    if (body?.error?.message) {
      return body.error.message
    }
    if (typeof body?.error === 'string') {
      return body.error
    }
  } catch {
    // A non-JSON error body keeps the status line as the message.
  }
  return `${path} → ${response.status}`
}

/**
 * One request, with the two behaviours both apps depend on.
 *
 * <p>Cookies travel with every call: the session is an HttpOnly cookie, so a
 * client that dropped `credentials` would authenticate as nobody. And a 204 has
 * no body — parsing it throws on a write that actually succeeded, which is the
 * drift the two copies had already grown.
 *
 * <p>The bearer is attached here, once, from the session the app installed at
 * boot. A typed client that sent its own header would be a second place that
 * decides whether a request is authenticated; a request with nobody signed in
 * carries no header at all rather than a placeholder the server would reject as
 * a revoked account.
 */
export async function request<T>(
  baseUrl: string,
  path: string,
  init: RequestInit = {},
): Promise<T> {
  const headers = new Headers(init.headers ?? {})
  if (!headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  const bearer = currentAccessToken()
  if (bearer !== null && !headers.has('Authorization')) {
    headers.set('Authorization', `Bearer ${bearer}`)
  }
  const response = await fetch(join(baseUrl, path), {
    ...init,
    credentials: 'include',
    headers,
  })
  if (!response.ok) {
    throw new ApiError(response.status, await messageFrom(response, path))
  }
  if (response.status === 204) {
    return undefined as T
  }
  return (await response.json()) as T
}

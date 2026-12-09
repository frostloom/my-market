/**
 * The shared HTTP layer both apps use.
 *
 * <p>Why one copy: the two apps talk to the same platform through different
 * services, but the parts that were wrong the first time — how the base URL is
 * joined, how a non-2xx becomes an error, how a 204 is handled — are identical
 * and were written twice. A defect fixed in one copy and not the other is how
 * the operations console decoded a numeric id as a string while the customer
 * app got it right. The apps keep their own wire types; this file owns only the
 * request mechanics.
 */

export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

/**
 * Joins a base URL and a path without doubling or dropping the separator.
 *
 * <p>The base is deployment configuration: an operator may write it with a
 * trailing slash, and a request that produced `//api/products` would 404.
 */
export function join(baseUrl: string, path: string): string {
  if (!baseUrl) {
    return path
  }
  return `${baseUrl.replace(/\/+$/, '')}${path}`
}

/**
 * Performs one request and decodes a 2xx JSON body.
 *
 * <p>A 204 has no body; parsing it would throw on a successful write. A non-2xx
 * becomes an ApiError carrying the server's own message when it sent one, so
 * the page shows the refusal rather than a bare status line.
 */
export async function request<T>(baseUrl: string, path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(join(baseUrl, path), {
    ...init,
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', ...(init.headers ?? {}) },
  })
  if (!response.ok) {
    let message = `${path} → ${response.status}`
    try {
      const body = await response.json()
      if (body?.error?.message) {
        message = body.error.message
      } else if (typeof body?.error === 'string') {
        message = body.error
      }
    } catch {
      // A non-JSON error body keeps the status line as the message.
    }
    throw new ApiError(response.status, message)
  }
  if (response.status === 204) {
    return undefined as T
  }
  return (await response.json()) as T
}

export type QueryValue = string | number | boolean | undefined | null
export type Query = Record<string, QueryValue | QueryValue[]>

export interface RequestOptions {
  query?: Query
  body?: unknown
  headers?: Record<string, string>
  signal?: AbortSignal
  auth?: boolean
}

export interface ApiErrorPayload {
  status: number
  code: string
  message: string
  retriable: boolean
}

export class ApiError extends Error implements ApiErrorPayload {
  readonly status: number
  readonly code: string
  readonly retriable: boolean
  readonly details?: unknown

  constructor(payload: ApiErrorPayload, details?: unknown) {
    super(payload.message)
    this.name = 'ApiError'
    this.status = payload.status
    this.code = payload.code
    this.retriable = payload.retriable
    this.details = details
  }
}

export interface ApiClientOptions {
  baseURL?: string
  getToken?: () => string | null | undefined | Promise<string | null | undefined>
  onUnauthorized?: () => void
  fetchImpl?: typeof fetch
}

export interface ApiClient {
  request<T = unknown>(method: string, path: string, options?: RequestOptions): Promise<T>
  get<T = unknown>(path: string, options?: RequestOptions): Promise<T>
  post<T = unknown>(path: string, body?: unknown, options?: RequestOptions): Promise<T>
  put<T = unknown>(path: string, body?: unknown, options?: RequestOptions): Promise<T>
  patch<T = unknown>(path: string, body?: unknown, options?: RequestOptions): Promise<T>
  delete<T = unknown>(path: string, options?: RequestOptions): Promise<T>
  streamSse(path: string, options: RequestOptions, onEvent: (event: SseEvent) => void): Promise<void>
}

export interface SseEvent {
  event: string
  data: string
}

function encodeQuery(query?: Query): string {
  if (!query) return ''
  const parts: string[] = []
  for (const [key, raw] of Object.entries(query)) {
    const values = Array.isArray(raw) ? raw : [raw]
    for (const value of values) {
      if (value === undefined || value === null) continue
      parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(String(value))}`)
    }
  }
  return parts.length ? `?${parts.join('&')}` : ''
}

function joinURL(baseURL: string, path: string): string {
  if (/^https?:\/\//i.test(path)) return path
  const base = baseURL.replace(/\/$/, '')
  return `${base}${path.startsWith('/') ? path : `/${path}`}`
}

function retriableStatus(status: number): boolean {
  return status === 408 || status === 429 || status >= 500
}

function normalizeError(status: number, payload: unknown, fallback: string): ApiError {
  let code = status ? `HTTP_${status}` : 'NETWORK_ERROR'
  let message = fallback
  let details: unknown
  if (payload && typeof payload === 'object') {
    const body = payload as Record<string, unknown>
    const outer = body.error
    if (outer && typeof outer === 'object') {
      const inner = outer as Record<string, unknown>
      if (typeof inner.code === 'string' && inner.code) code = inner.code
      if (typeof inner.message === 'string' && inner.message) message = inner.message
      if (typeof inner.type === 'string' && !code) code = inner.type
      details = inner
    } else if (typeof outer === 'string' && outer) {
      message = outer
    } else if (typeof body.message === 'string' && body.message) {
      message = body.message
      if (typeof body.code === 'string' && body.code) code = body.code
      details = body
    }
  }
  return new ApiError({ status, code, message, retriable: retriableStatus(status) }, details)
}

async function parseResponseBody(response: Response): Promise<unknown> {
  if (response.status === 204 || response.status === 205) return undefined
  const type = response.headers.get('content-type') || ''
  if (type.includes('application/json')) {
    return response.json().catch(() => undefined)
  }
  const text = await response.text()
  if (!text) return undefined
  try {
    return JSON.parse(text)
  } catch {
    return text
  }
}

export function createApiClient(options: ApiClientOptions = {}): ApiClient {
  const baseURL = options.baseURL ?? ''
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)

  const buildHeaders = async (
    headers: Record<string, string> | undefined,
    auth: boolean,
  ): Promise<Record<string, string>> => {
    const merged: Record<string, string> = { Accept: 'application/json', ...(headers ?? {}) }
    if (auth) {
      const token = await options.getToken?.()
      if (token) merged.Authorization = `Bearer ${token}`
    }
    return merged
  }

  const request = async <T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> => {
    const headers = await buildHeaders(opts.headers, opts.auth !== false)
    let body: BodyInit | undefined
    if (opts.body !== undefined) {
      if (typeof opts.body === 'string' || opts.body instanceof FormData || opts.body instanceof Blob) {
        body = opts.body as BodyInit
      } else {
        body = JSON.stringify(opts.body)
        if (!headers['Content-Type']) headers['Content-Type'] = 'application/json'
      }
    }
    let response: Response
    try {
      response = await fetchImpl(joinURL(baseURL, path) + encodeQuery(opts.query), {
        method,
        headers,
        body,
        signal: opts.signal,
        credentials: 'same-origin',
      })
    } catch (error) {
      if (error instanceof DOMException && error.name === 'AbortError') throw error
      throw new ApiError({
        status: 0,
        code: 'NETWORK_ERROR',
        message: '网络连接失败，请稍后重试',
        retriable: true,
      })
    }
    const payload = await parseResponseBody(response)
    if (!response.ok) {
      if (response.status === 401 && opts.auth !== false) options.onUnauthorized?.()
      throw normalizeError(response.status, payload, response.statusText || '请求失败')
    }
    return payload as T
  }

  return {
    request,
    get: (path, opts) => request('GET', path, opts),
    post: (path, body, opts) => request('POST', path, { ...opts, body }),
    put: (path, body, opts) => request('PUT', path, { ...opts, body }),
    patch: (path, body, opts) => request('PATCH', path, { ...opts, body }),
    delete: (path, opts) => request('DELETE', path, opts),
    streamSse: async (path, opts, onEvent) => {
      const headers = await buildHeaders(
        { ...(opts.headers ?? {}), Accept: 'text/event-stream' },
        opts.auth !== false,
      )
      let response: Response
      try {
        response = await fetchImpl(joinURL(baseURL, path) + encodeQuery(opts.query), {
          method: 'POST',
          headers,
          body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
          signal: opts.signal,
          credentials: 'same-origin',
        })
      } catch (error) {
        if (error instanceof DOMException && error.name === 'AbortError') throw error
        throw new ApiError({
          status: 0,
          code: 'NETWORK_ERROR',
          message: '网络连接失败，请稍后重试',
          retriable: true,
        })
      }
      if (!response.ok) {
        const payload = await parseResponseBody(response)
        if (response.status === 401 && opts.auth !== false) options.onUnauthorized?.()
        throw normalizeError(response.status, payload, response.statusText || '请求失败')
      }
      if (!response.body) throw new Error('SSE response body is empty')
      const reader = response.body.getReader()
      const decoder = new TextDecoder()
      let buffer = ''
      const flush = (block: string) => {
        let event = 'message'
        const data: string[] = []
        for (const line of block.split(/\r?\n/)) {
          if (line.startsWith(':')) continue
          if (line.startsWith('event:')) event = line.slice(6).trim()
          else if (line.startsWith('data:')) data.push(line.slice(5).trimStart())
        }
        if (data.length) onEvent({ event, data: data.join('\n') })
      }
      while (true) {
        const { done, value } = await reader.read()
        if (done) break
        buffer += decoder.decode(value, { stream: true })
        let boundary = buffer.search(/\r?\n\r?\n/)
        while (boundary >= 0) {
          const block = buffer.slice(0, boundary)
          buffer = buffer.slice(boundary + (buffer[boundary] === '\r' ? 4 : 2))
          if (block.trim()) flush(block)
          boundary = buffer.search(/\r?\n\r?\n/)
        }
      }
      if (buffer.trim()) flush(buffer)
    },
  }
}

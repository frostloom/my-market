export interface MockRoute {
  method?: string
  path: string | RegExp
  status?: number
  body?: unknown
  headers?: Record<string, string>
}

export function createFetchMock(routes: MockRoute[]): typeof fetch {
  return (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = (init?.method ?? 'GET').toUpperCase()
    const route = routes.find((candidate) => {
      if (candidate.method && candidate.method.toUpperCase() !== method) return false
      return typeof candidate.path === 'string' ? url.startsWith(candidate.path) : candidate.path.test(url)
    })
    if (!route) return new Response(JSON.stringify({ error: `unmocked ${method} ${url}` }), { status: 404 })
    const status = route.status ?? 200
    const body = route.body === undefined ? '' : typeof route.body === 'string' ? route.body : JSON.stringify(route.body)
    return new Response(body, {
      status,
      headers: { 'content-type': 'application/json', ...(route.headers ?? {}) },
    })
  }) as typeof fetch
}

import { describe, expect, it, vi } from 'vitest'
import { ApiError, createApiClient } from './http'

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'content-type': 'application/json' },
    ...init,
  })
}

describe('createApiClient', () => {
  it('adds bearer token, query and JSON body', async () => {
    const fetchImpl = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => jsonResponse({ ok: true }))
    const client = createApiClient({ baseURL: 'http://localhost', getToken: () => 'tok', fetchImpl: fetchImpl as typeof fetch })
    const result = await client.post('/api/cart/lines', { productId: 1 }, { query: { q: 'a b', ids: [1, 2] } })
    expect(result).toEqual({ ok: true })
    const [url, init] = fetchImpl.mock.calls[0]
    expect(url).toBe('http://localhost/api/cart/lines?q=a%20b&ids=1&ids=2')
    expect((init?.headers as Record<string, string>).Authorization).toBe('Bearer tok')
    expect(init?.body).toBe(JSON.stringify({ productId: 1 }))
    expect((init?.headers as Record<string, string>)['Content-Type']).toBe('application/json')
  })

  it('normalizes Java and Go errors', async () => {
    const fetchImpl = vi.fn(async () => jsonResponse({ error: { code: 'CONFLICT', message: 'stale' } }, { status: 409 }))
    const client = createApiClient({ fetchImpl: fetchImpl as typeof fetch })
    await expect(client.get('/x')).rejects.toMatchObject({
      status: 409,
      code: 'CONFLICT',
      message: 'stale',
      retriable: false,
    })
    const goFetch = vi.fn(async () => jsonResponse({ error: 'message 不能为空' }, { status: 400 }))
    const goClient = createApiClient({ fetchImpl: goFetch as typeof fetch })
    await expect(goClient.post('/chat', {})).rejects.toMatchObject({ status: 400, message: 'message 不能为空' })
  })

  it('calls onUnauthorized on 401 and marks network errors retriable', async () => {
    const onUnauthorized = vi.fn()
    const fetchImpl = vi.fn(async () => jsonResponse({ error: 'invalid token' }, { status: 401 }))
    const client = createApiClient({ onUnauthorized, fetchImpl: fetchImpl as typeof fetch })
    await expect(client.get('/api/ai/me')).rejects.toBeInstanceOf(ApiError)
    expect(onUnauthorized).toHaveBeenCalledOnce()

    const failing = createApiClient({ fetchImpl: vi.fn(async () => { throw new TypeError('boom') }) as typeof fetch })
    await expect(failing.get('/x')).rejects.toMatchObject({ status: 0, code: 'NETWORK_ERROR', retriable: true })
  })

  it('parses SSE events and forwards done payload', async () => {
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode('event: meta\ndata: {"session_id":"s1"}\n\n'))
        controller.enqueue(new TextEncoder().encode('event: delta\ndata: {"delta":"你"}\n\nevent: done\ndata: {"reply":"你好"}\n\n'))
        controller.close()
      },
    })
    const fetchImpl = vi.fn(async () => new Response(stream, { status: 200, headers: { 'content-type': 'text/event-stream' } }))
    const client = createApiClient({ getToken: () => 'tok', fetchImpl: fetchImpl as typeof fetch })
    const events: Array<{ event: string; data: string }> = []
    await client.streamSse('/api/ai/assistant/chat', { body: { message: 'hi', stream: true } }, (event) => events.push(event))
    expect(events.map((event) => event.event)).toEqual(['meta', 'delta', 'done'])
    expect(JSON.parse(events[2].data)).toEqual({ reply: '你好' })
  })
})

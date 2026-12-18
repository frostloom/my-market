import { describe, expect, it, vi } from 'vitest'
import { createApiClient } from './http'
import { createCustomerApi, createOperationsApi } from './domains'

describe('domain clients', () => {
  it('routes customer chat and workspaces through the provided endpoints', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } }))
    const client = createApiClient({ fetchImpl: fetchImpl as typeof fetch })
    const api = createCustomerApi(client)
    await api.chat({ message: '你好' })
    await api.action({ session_id: 's1', action_id: 'a1', decision: 'confirm' }, 7)
    await api.workspaceMembers(7)
    await api.saveProfile({ displayName: '小林' })
    expect(fetchImpl.mock.calls.map(([url]) => String(url))).toEqual([
      '/api/ai/assistant/chat',
      '/api/ai/workspaces/7/actions',
      '/api/ai/workspaces/7/members',
      '/api/me/profile',
    ])
  })

  it('routes operations merchant and platform endpoints', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } }))
    const client = createApiClient({ fetchImpl: fetchImpl as typeof fetch })
    const api = createOperationsApi(client)
    await api.products(3)
    await api.pendingProducts()
    await api.reviewProduct(9, { decision: 'APPROVE', expectedVersion: 2 })
    await api.analyticsMetric('gmv', { from: 'a', to: 'b' })
    await api.adminGet('/overview')
    expect(fetchImpl.mock.calls.map(([url]) => String(url))).toEqual([
      '/api/products?shopId=3',
      '/api/products/review-queue',
      '/api/products/9/review',
      '/api/analytics/metrics/gmv?from=a&to=b',
      '/api/ai/admin/overview',
    ])
  })

  it('unwraps items envelopes for workspace, model and plan lists', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => new Response('{"items":[{"id":1}]}', { status: 200, headers: { 'content-type': 'application/json' } }))
    const client = createApiClient({ fetchImpl: fetchImpl as typeof fetch })
    const api = createCustomerApi(client)
    expect(await api.workspaces()).toEqual([{ id: 1 }])
    expect(await api.workspaceMembers(7)).toEqual([{ id: 1 }])
    expect(await api.workspaceKeys(7)).toEqual([{ id: 1 }])
    expect(await api.models()).toEqual([{ id: 1 }])
    expect(await api.plans()).toEqual([{ id: 1 }])
  })
})

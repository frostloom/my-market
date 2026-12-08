import { afterEach, describe, expect, it, vi } from 'vitest'
import { OperationsApi } from './api'

/**
 * The operations client calls endpoints the edge service actually exposes.
 *
 * <p>Every path here was read from `ProductController` and
 * `MerchantApplicationController`. The approval routes were added with the
 * operator queue: `GET /api/merchants/applications` lists what is waiting and
 * `POST .../{id}/approve` mints the merchant and shop at the version the queue
 * showed.
 *
 * <p>Each test names the change that would break it.
 */

function stubFetch(body: unknown = {}, status = 200) {
  const calls: { url: string; init?: RequestInit }[] = []
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return Promise.resolve(
      new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
    )
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('the operations client matches the edge service', () => {
  it('creates a draft with POST /api/products and sends the price with it', async () => {
    const calls = stubFetch({ productId: 1 }, 201)
    await new OperationsApi('http://edge.test').createProductDraft('7', '机械键盘', 29900)
    expect(calls[0].url).toBe('http://edge.test/api/products')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      shopId: '7',
      name: '机械键盘',
      priceCents: 29900,
    })
  })

  it('submits a product at the version the caller read', async () => {
    const calls = stubFetch({ productId: 1 })
    await new OperationsApi('http://edge.test').submitProduct('1', 3)
    expect(calls[0].url).toBe('http://edge.test/api/products/1/submit')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ expectedVersion: 3 })
  })

  it('reviews a product with an explicit decision', async () => {
    const calls = stubFetch({ productId: 1 })
    await new OperationsApi('http://edge.test').reviewProduct('1', 'APPROVE', 4)
    expect(calls[0].url).toBe('http://edge.test/api/products/1/review')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      decision: 'APPROVE',
      expectedVersion: 4,
    })
  })

  it('sends a REJECT decision as a rejection, not an approval with a flag', async () => {
    const calls = stubFetch({ productId: 1 })
    await new OperationsApi('http://edge.test').reviewProduct('1', 'REJECT', 4)
    expect(JSON.parse(String(calls[0].init?.body)).decision).toBe('REJECT')
  })

  it('applies as a merchant with POST /api/merchants/applications', async () => {
    const calls = stubFetch(9, 201)
    await new OperationsApi('http://edge.test').applyAsMerchant('小店', '13800000000')
    expect(calls[0].url).toBe('http://edge.test/api/merchants/applications')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      shopName: '小店',
      contactPhone: '13800000000',
    })
  })

  it('lists the approval queue with GET /api/merchants/applications', async () => {
    const calls = stubFetch([{ applicationId: 1, shopName: '小店', status: 'PENDING', version: 1 }])
    await new OperationsApi('http://edge.test').listApplications()
    expect(calls[0].url).toBe('http://edge.test/api/merchants/applications')
    expect(calls[0].init?.method ?? 'GET').toBe('GET')
  })

  it('approves at the version the queue showed', async () => {
    const calls = stubFetch({ applicationId: 1, merchantId: 2, shopId: 3 })
    await new OperationsApi('http://edge.test').approveApplication('1', 4)
    expect(calls[0].url).toBe('http://edge.test/api/merchants/applications/1/approve')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ expectedVersion: 4 })
  })
})
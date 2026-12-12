import { afterEach, describe, expect, it, vi } from 'vitest'
import { MerchantApi } from './api'

/**
 * The merchant client calls the endpoints the edge service exposes.
 *
 * <p>Each path was read from `MerchantApplicationController` and
 * `MyShopsController`. The onboarding read is `GET .../mine`, which answers
 * from the verified subject — the client never names whose application it
 * wants, and a 204 is "never applied", not an error.
 *
 * <p>Each test names the change that would break it.
 */
function stubFetch(body: unknown = {}, status = 200) {
  const calls: { url: string; init?: RequestInit }[] = []
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    const response =
      status === 204
        ? new Response(null, { status })
        : new Response(JSON.stringify(body), {
            status,
            headers: { 'Content-Type': 'application/json' },
          })
    return Promise.resolve(response)
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('merchant client endpoints', () => {
  it('reads the caller\'s own application with GET /api/merchants/applications/mine', async () => {
    const calls = stubFetch({ applicationId: 3, status: 'PENDING', version: 1 })

    const application = await new MerchantApi('http://edge.test').myApplication()

    expect(calls[0].url).toBe('http://edge.test/api/merchants/applications/mine')
    expect(calls[0].init?.method ?? 'GET').toBe('GET')
    expect(application?.applicationId).toBe(3)
  })

  /**
   * Fails if a 204 is parsed as a body. The shared transport returns undefined
   * for no content; the client must turn that into null, not throw.
   */
  it('reads 204 as "never applied" rather than an error', async () => {
    stubFetch(undefined, 204)

    await expect(new MerchantApi('http://edge.test').myApplication()).resolves.toBeNull()
  })

  /**
   * Fails if the client sends a subject. The applicant is the token's subject;
   * a body field would be a second answer to "who is this for".
   */
  it('applies without naming a subject', async () => {
    const calls = stubFetch(9, 201)

    await new MerchantApi('http://edge.test').applyAsMerchant('林记百货', '13800000000')

    expect(calls[0].url).toBe('http://edge.test/api/merchants/applications')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      shopName: '林记百货',
      contactPhone: '13800000000',
    })
  })

  it('reads one shop\'s roster from the membership route', async () => {
    const calls = stubFetch([{ subjectId: 'owner-1', role: 'OWNER' }])

    await new MerchantApi('http://edge.test').listShopMembers(7)

    expect(calls[0].url).toBe('http://edge.test/api/shops/7/members')
    expect(calls[0].init?.method ?? 'GET').toBe('GET')
  })

  it('grants STAFF through the shop membership route', async () => {
    const calls = stubFetch({ subjectId: 'staff-1', role: 'STAFF' }, 201)

    await new MerchantApi('http://edge.test').grantShopMember(7, 'staff-1')

    expect(calls[0].url).toBe('http://edge.test/api/shops/7/members')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      subjectId: 'staff-1',
      role: 'STAFF',
    })
  })

  it('encodes the subject when removing a member', async () => {
    const calls = stubFetch(undefined, 204)

    await new MerchantApi('http://edge.test').revokeShopMember(7, 'staff/user')

    expect(calls[0].url).toBe('http://edge.test/api/shops/7/members/staff%2Fuser')
    expect(calls[0].init?.method).toBe('DELETE')
  })
})

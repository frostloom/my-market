import { describe, expect, it, vi } from 'vitest'
import { createBehaviorEvent, createTelemetry, validateBehaviorEvent } from './index'

describe('behavior telemetry', () => {
  it('builds the shared async envelope the collector accepts', () => {
    const event = createBehaviorEvent('PageViewed', { page_view_id: 'pv1', page_route: '/home' }, true)
    expect(event.kind).toBe('behavior')
    expect(event.domain_owner).toBe('commerce/trade')
    expect(event.payload).toEqual({ page_view_id: 'pv1', page_route: '/home', consent: true, bot: false })
    expect(validateBehaviorEvent(event)).toEqual([])
  })

  it('assigns domain owners and rejects undeclared fields', () => {
    const event = createBehaviorEvent('PageViewed', { page_view_id: 'pv1', page_route: '/home', email: 'x' }, true)
    expect(validateBehaviorEvent(event)).toContain('forbidden field email')
    const missing = createBehaviorEvent('ProductClicked', { click_id: 'c1' }, true)
    expect(validateBehaviorEvent(missing).join(',')).toContain('missing exposure_id')
    expect(createBehaviorEvent('ConversationOpened', {
      open_observation_id: 'o1', conversation_id: 'c1',
    }, true).domain_owner).toBe('commerce/messaging')
    expect(createBehaviorEvent('CouponOfferExposed', {
      exposure_id: 'e1', coupon_template_id: 't1', shop_id: '0',
    }, true).domain_owner).toBe('commerce/marketing')
  })

  it('does not collect without consent and sends declared events with bearer token', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) =>
      new Response(JSON.stringify({ accepted: 1, duplicates: 0, buffered: 0, dropped: 0 }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    )
    const telemetry = createTelemetry({ getToken: () => 'tok', fetchImpl: fetchImpl as typeof fetch })
    expect(telemetry.track('PageViewed', { page_view_id: 'pv1', page_route: '/' })).toBeNull()
    telemetry.setConsent(true)
    const event = telemetry.track('PageViewed', { page_view_id: 'pv1', page_route: '/' })
    expect(event).not.toBeNull()
    await expect(telemetry.send(event ? [event] : [])).resolves.toEqual({ accepted: 1, buffered: 0, dropped: 0 })
    const [url, init] = fetchImpl.mock.calls[0]
    expect(url).toBe('/api/events')
    expect((init?.headers as Record<string, string>).Authorization).toBe('Bearer tok')
    const sent = JSON.parse(String(init?.body))
    expect(sent.events[0]).toMatchObject({
      event_id: event?.event_id,
      business_id: 'pv1',
      kind: 'behavior',
      type: 'PageViewed',
      version: 'v1',
      payload: { page_view_id: 'pv1', page_route: '/', consent: true, bot: false },
    })
    expect(sent.events[0]).not.toHaveProperty('consent')
  })

  it('batches record calls and flushes once', async () => {
    const fetchImpl = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) =>
      new Response(JSON.stringify({ accepted: 2, buffered: 0, dropped: 0 }), { status: 200 }),
    )
    const telemetry = createTelemetry({ getToken: () => 'tok', fetchImpl: fetchImpl as typeof fetch })
    telemetry.setConsent(true)
    telemetry.record('PageViewed', { page_view_id: 'pv1', page_route: '/' })
    telemetry.record('SearchPerformed', { search_id: 's1', result_count: 2 })
    await telemetry.flush()
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(fetchImpl).toHaveBeenCalledTimes(1)
    expect(JSON.parse(String(fetchImpl.mock.calls[0][1]?.body)).events).toHaveLength(2)
  })
})

import { describe, expect, it, vi } from 'vitest'
import { createBehaviorEvent, createTelemetry, validateBehaviorEvent } from './index'

describe('behavior telemetry', () => {
  it('rejects unknown and undeclared fields', () => {
    const event = createBehaviorEvent('PageViewed', { page_view_id: 'pv1', page_route: '/home', email: 'x' }, true)
    expect(validateBehaviorEvent(event)).toContain('forbidden field email')
    const missing = createBehaviorEvent('ProductClicked', { click_id: 'c1' }, true)
    expect(validateBehaviorEvent(missing).join(',')).toContain('missing exposure_id')
  })

  it('does not collect without consent and sends declared events with bearer token', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) =>
      new Response(JSON.stringify({ accepted: 1, buffered: 0, dropped: 0 }), {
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
  })
})

/**
 * Analytics for the operations app (Plan 4 Task 4's read surface).
 *
 * <p>The query API answers only approved metrics: the metric is a path segment,
 * the window is two RFC3339 instants. The page must not send SQL, and it must
 * keep a null value distinct from zero — "nobody was measured" is not "nobody
 * converted".
 *
 * <p>Every test names the change that would break it.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { OperationsApi } from '../shared/api'
import { fetchMetric, METRICS } from './analytics'

function stubFetch(body: unknown, status = 200) {
  const calls: string[] = []
  vi.stubGlobal('fetch', (url: string) => {
    calls.push(url)
    return Promise.resolve(
      new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
    )
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('operations analytics', () => {
  /**
   * Fails if the window is sent in anything but RFC3339 UTC. The query API
   * parses the two instants and refuses anything else; a local-time string
   * would shift every metric by the browser's offset.
   */
  it('fetchMetric sends an RFC3339 UTC window', async () => {
    const calls = stubFetch({ metric: 'payment_conversion_rate', kind: 'rate', value: 0.5 })

    const from = new Date('2026-12-01T00:00:00Z')
    const to = new Date('2026-12-02T00:00:00Z')
    await fetchMetric(new OperationsApi('http://api.test'), 'payment_conversion_rate', from, to)

    expect(calls).toHaveLength(1)
    expect(calls[0]).toBe(
      'http://api.test/v1/metrics/payment_conversion_rate?from=2026-12-01T00%3A00%3A00.000Z&to=2026-12-02T00%3A00%3A00.000Z',
    )
  })

  /**
   * Fails if a null value is coerced to zero. An empty cohort must render as
   * "—", not as 0%, which would claim a measured failure that never happened.
   */
  it('keeps a null value distinct from zero', async () => {
    stubFetch({ metric: 'payment_conversion_rate', kind: 'rate', value: null })

    const result = await fetchMetric(
      new OperationsApi('http://api.test'),
      'payment_conversion_rate',
      new Date('2026-12-01T00:00:00Z'),
      new Date('2026-12-02T00:00:00Z'),
    )

    expect(result.value).toBeNull()
    expect(result.value).not.toBe(0)
  })

  /**
   * Fails if the page offers a metric the catalogue does not define. The list
   * is the reviewed metrics document's names; an invented name would 404 and
   * read as an outage.
   */
  it('offers only reviewed metrics', () => {
    expect(METRICS).toContain('payment_conversion_rate')
    expect(METRICS).toContain('ai_request_success_rate')
    expect(METRICS).not.toContain('revenue_forecast')
    expect(new Set(METRICS).size).toBe(METRICS.length)
  })
})

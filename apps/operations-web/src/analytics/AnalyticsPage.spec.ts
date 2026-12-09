import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AnalyticsPage from './AnalyticsPage.vue'
import { OperationsApi, ApiError } from '../shared/api'
import type { MetricResult, MetricName } from './analytics'

class FakeOps extends OperationsApi {
  result: MetricResult | null = null
  fail: ApiError | null = null
  asked: { metric: MetricName; from: Date; to: Date }[] = []

  override async get<T>(path: string): Promise<T> {
    // The page goes through fetchMetric, which calls this client's get().
    if (this.fail) {
      throw this.fail
    }
    const metric = decodeURIComponent(path.split('/')[3].split('?')[0]) as MetricName
    const params = new URLSearchParams(path.split('?')[1])
    this.asked.push({
      metric,
      from: new Date(params.get('from') as string),
      to: new Date(params.get('to') as string),
    })
    return this.result as unknown as T
  }
}

async function mounted(api = new FakeOps()) {
  const wrapper = mount(AnalyticsPage, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

function metric(value: number | null, kind: 'rate' | 'sum' = 'rate'): MetricResult {
  return {
    metric: 'ai_request_success_rate',
    kind,
    from: '2026-12-01T00:00:00Z',
    to: '2026-12-08T00:00:00Z',
    value,
  }
}

describe('analytics page', () => {
  it('formats a rate as a percentage', async () => {
    const api = new FakeOps()
    api.result = metric(0.75)
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="value"]').text()).toBe('75.00%')
  })

  it('formats a sum as its plain value', async () => {
    const api = new FakeOps()
    api.result = metric(1204, 'sum')
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="value"]').text()).toBe('1204')
  })

  it('shows a null as a dash, never as zero', async () => {
    const api = new FakeOps()
    api.result = metric(null)
    const { wrapper } = await mounted(api)
    // Zero would claim nobody converted; null means nobody was measured.
    expect(wrapper.find('[data-test="value"]').text()).toBe('—')
  })

  it('sends the metric name and a UTC window', async () => {
    const api = new FakeOps()
    api.result = metric(1)
    const { wrapper } = await mounted(api)
    await wrapper.find('[data-test="load"]').trigger('click')
    await flushPromises()
    expect(api.asked[0].metric).toBe('ai_request_success_rate')
    // Both ends are UTC midnight, so a local-time string cannot shift a metric.
    expect(api.asked[0].to.getUTCHours()).toBe(0)
    expect(api.asked[0].from.getUTCHours()).toBe(0)
  })

  it('shows a refusal instead of a stale number', async () => {
    const api = new FakeOps()
    api.fail = new ApiError(404, 'the metric is not in the approved catalogue')
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="error"]').text()).toContain('not in the approved catalogue')
  })

  it('survives a response whose window is missing or unparseable', async () => {
    const api = new FakeOps()
    // A malformed window used to throw inside the render function — an invalid
    // Date makes toISOString a RangeError — which blanked the whole page. The
    // figure is still the answer; only the caption loses its dates.
    api.result = { ...metric(0.5), from: 'not-a-date', to: '' }
    const { wrapper } = await mounted(api)
    expect(wrapper.find('[data-test="value"]').text()).toBe('50.00%')
    expect(wrapper.find('[data-test="window"]').text()).toBe('— 至 —')
  })
})

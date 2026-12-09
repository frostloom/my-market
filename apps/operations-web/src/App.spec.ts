import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import App from './App.vue'
import { OperationsApi } from './shared/api'

/**
 * The operations app's navigation.
 *
 * <p>Each test names the behaviour a regression would break.
 */
class FakeOps extends OperationsApi {
  override async get<T>(path: string): Promise<T> {
    // The navigation tests mount whatever screen the hash names, so the fake
    // answers each screen's shape: a metric object for the dashboard, a list
    // for every queue. One shape for all paths made the queue screens throw.
    if (path.startsWith('/v1/metrics/')) {
      return {
        metric: 'ai_request_success_rate',
        kind: 'rate',
        from: '2026-12-01T00:00:00Z',
        to: '2026-12-08T00:00:00Z',
        value: 0.5,
      } as unknown as T
    }
    return [] as unknown as T
  }
}

async function mountedAt(hash: string) {
  window.location.hash = hash
  const wrapper = mount(App, { props: { api: new FakeOps() } })
  await flushPromises()
  return wrapper
}

afterEach(() => {
  window.location.hash = ''
})

describe('operations app navigation', () => {
  it('defaults to the analytics dashboard', async () => {
    // The console opens on what the market is doing, not on a form: an
    // operator's first question is how the day is going.
    const wrapper = await mountedAt('')
    expect(wrapper.find('[data-test="nav-analytics"]').attributes('aria-current')).toBe('page')
  })

  it('renders the analytics screen at #/analytics', async () => {
    const wrapper = await mountedAt('#/analytics')
    expect(wrapper.text()).toContain('经营分析')
  })

  it('falls back to the dashboard for an unknown hash', async () => {
    const wrapper = await mountedAt('#/nonsense')
    expect(wrapper.find('[data-test="nav-analytics"]').attributes('aria-current')).toBe('page')
  })

  it('renders the fulfilment queue at #/fulfillment', async () => {
    const wrapper = await mountedAt('#/fulfillment')
    expect(wrapper.find('[data-test="nav-fulfillment"]').attributes('aria-current')).toBe('page')
    expect(wrapper.text()).toContain('履约队列')
  })

  it('renders the seckill view at #/seckill', async () => {
    const wrapper = await mountedAt('#/seckill')
    expect(wrapper.find('[data-test="nav-seckill"]').attributes('aria-current')).toBe('page')
    expect(wrapper.text()).toContain('秒杀运营')
  })

  it('writes the hash when a tab is clicked', async () => {
    const wrapper = await mountedAt('')
    await wrapper.find('[data-test="nav-analytics"]').trigger('click')
    expect(window.location.hash).toBe('#/analytics')
  })
})

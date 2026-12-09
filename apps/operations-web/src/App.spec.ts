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
  override async get<T>(): Promise<T> {
    return {
      metric: 'ai_request_success_rate',
      kind: 'rate',
      from: '2026-12-01T00:00:00Z',
      to: '2026-12-08T00:00:00Z',
      value: 0.5,
    } as unknown as T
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
  it('defaults to the merchant console', async () => {
    const wrapper = await mountedAt('')
    expect(wrapper.find('[data-test="nav-merchant"]').attributes('aria-current')).toBe('page')
  })

  it('renders the analytics screen at #/analytics', async () => {
    const wrapper = await mountedAt('#/analytics')
    expect(wrapper.text()).toContain('经营分析')
  })

  it('falls back to the console for an unknown hash', async () => {
    const wrapper = await mountedAt('#/nonsense')
    expect(wrapper.find('[data-test="nav-merchant"]').attributes('aria-current')).toBe('page')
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

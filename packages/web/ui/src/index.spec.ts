import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { formatDate, formatMoney } from './index'
import StatusBadge from './StatusBadge.vue'

describe('ui helpers', () => {
  it('formats money from cents', () => {
    expect(formatMoney(12345)).toBe('¥123.45')
    expect(formatMoney(0)).toBe('¥0.00')
    expect(formatMoney(-5)).toBe('-¥0.05')
  })

  it('renders status badge tones', () => {
    const wrapper = mount(StatusBadge, { props: { status: 'PAID' } })
    expect(wrapper.text()).toBe('PAID')
    expect(wrapper.classes()).toContain('ok')
    expect(formatDate('not-a-date')).toBe('not-a-date')
  })
})

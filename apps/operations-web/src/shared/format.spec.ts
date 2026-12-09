import { describe, expect, it } from 'vitest'
import { count, describeFailure, money, timestamp } from './format'

/**
 * The console's shared formatting.
 *
 * <p>What is pinned: a price is plain yuan with two decimals, a missing instant
 * is a dash rather than "Invalid Date", and a transport-level failure becomes a
 * sentence an operator can act on instead of the dev proxy's raw URL.
 */
describe('formatting', () => {
  it('renders cents as plain yuan with two decimals', () => {
    expect(money(29900)).toBe('299.00')
    expect(money(1990)).toBe('19.90')
    expect(money(0)).toBe('0.00')
  })

  it('renders a count without grouping', () => {
    expect(count(1234567)).toBe('1234567')
  })

  it('renders an instant as local date and time', () => {
    const at = new Date(2026, 11, 9, 14, 5)
    expect(timestamp(at.toISOString())).toBe('2026-12-09 14:05')
  })

  it('renders a missing or unparseable instant as a dash or the value', () => {
    expect(timestamp(null)).toBe('—')
    expect(timestamp(undefined)).toBe('—')
    expect(timestamp('not-a-date')).toBe('not-a-date')
  })

  it('passes a domain refusal through untouched', () => {
    expect(describeFailure(409, '订单已被另一名运营重试')).toBe('订单已被另一名运营重试')
    // The server's own 403 text is more specific than any generic sentence.
    expect(describeFailure(403, '只有平台运营可以查看履约队列')).toBe('只有平台运营可以查看履约队列')
  })

  it('replaces a transport-level status line with something actionable', () => {
    // This is what the shared transport produces when the dev proxy has no
    // backend behind it; an operator cannot act on a URL.
    expect(describeFailure(500, '/v1/metrics/ai_request_success_rate?from=x → 500')).toBe(
      '请求失败（HTTP 500），请稍后重试。',
    )
  })

  it('explains an unreachable service', () => {
    expect(describeFailure(0, 'anything')).toContain('服务暂时不可用')
    expect(describeFailure(502, 'anything')).toContain('服务暂时不可用')
  })
})

import { describe, expect, it } from 'vitest'
import { harnessEnabled, rollupInput } from '../build-entries'

/**
 * What a production build contains.
 *
 * <p>The browser-acceptance page accepts a bearer from a text field. Shipping
 * it in the product bundle puts a page that takes tokens on the app's own
 * origin; it is a test tool and must be opt-in. Each test names the change that
 * would break it.
 */
describe('production build entries', () => {
  /** Fails if the harness is built by default. */
  it('excludesTheHarnessUnlessTheBuildAsksForIt', () => {
    expect(harnessEnabled({})).toBe(false)
    expect(Object.keys(rollupInput('/app', {}))).toEqual(['main'])
  })

  /** Fails if the opt-in no longer produces the harness entry the suite runs. */
  it('includesTheHarnessWhenTheBuildAsksForIt', () => {
    expect(harnessEnabled({ VITE_BROWSER_HARNESS: '1' })).toBe(true)
    expect(Object.keys(rollupInput('/app', { VITE_BROWSER_HARNESS: '1' }))).toEqual(['main', 'harness'])
  })
})

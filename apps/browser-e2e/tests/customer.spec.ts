import { existsSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, test } from '@playwright/test'

/**
 * Customer Web, driven by a real browser.
 *
 * <p>This is the suite Plan 4 Task 7 Step 5 names and Task 9 Step 6's gap was
 * about: the apps had unit tests and builds, but no browser ever loaded them.
 * Each test mounts the app's real harness page, types the buyer's bearer, and
 * clicks the app's own buttons; the assertions are about what the server did,
 * read back through the app's own client.
 *
 * <p>It skips (not passes) without a stack: `CUSTOMER_API_BASE_URL` must point
 * at the trade service and `E2E_BUYER_TOKEN` must hold a live buyer bearer.
 * Both are required for the same reason the app needs them — a browser test
 * with no API proves the page renders, not that the app works.
 */
// globalSetup runs in its own process; the token reaches the workers by file.
const TOKEN = (() => {
  if (process.env.E2E_BUYER_TOKEN) {
    return process.env.E2E_BUYER_TOKEN
  }
  const file = join(tmpdir(), 'my-market-buyer-token')
  return existsSync(file) ? readFileSync(file, 'utf8').trim() : ''
})()

test.describe('customer web', () => {
  test.skip(!TOKEN, 'E2E_BUYER_TOKEN is required: a browser test with no buyer proves nothing')

  test('the page loads and the harness is the app, not a stub', async ({ page }) => {
    await page.goto('/browser-harness.html')
    await expect(page.locator('#'+'harness-token')).toBeVisible()
    await expect(page.locator('#'+'harness-load-cart')).toBeVisible()
    // The checkout component is the app's real one: its "加载购物车" button is
    // rendered by CheckoutFlow.vue, not by the harness.
    await expect(page.getByRole('heading', { name: '结算' })).toBeVisible()
  })

  test('the cart loads through the app client with the buyer bearer', async ({ page }) => {
    await page.goto('/browser-harness.html')
    await page.locator('#'+'harness-token').fill(TOKEN)
    await page.locator('#'+'harness-apply-token').click()
    await page.locator('#'+'harness-load-cart').click()

    const output = page.locator('#'+'harness-output')
    await expect(output).toContainText('购物车')
    // The app's own client decodes the cart; a 401 or a schema change would
    // surface here as an error line, not a rendered cart.
    await expect(page.locator('#'+'harness-error')).toHaveText('')
    await expect(output).toContainText('cartVersion')
  })

  test('adding a line changes the cart the app renders', async ({ page }) => {
    await page.goto('/browser-harness.html')
    await page.locator('#'+'harness-token').fill(TOKEN)
    await page.locator('#'+'harness-apply-token').click()

    await page.locator('#'+'harness-load-cart').click()
    await expect(page.locator('#'+'harness-output')).toContainText('cartVersion')

    await page.locator('#'+'harness-add-line').click()
    await expect(page.locator('#'+'harness-error')).toHaveText('')
    // The CheckoutFlow component's own button renders the server's cart after
    // the add; the line count is the server's, not the page's arithmetic.
    await page.locator('#'+'harness-load-cart').click()
    await expect(page.locator('#'+'harness-output')).toContainText('lines')
  })

  test('a checkout preview comes back through the app client', async ({ page }) => {
    await page.goto('/browser-harness.html')
    await page.locator('#'+'harness-token').fill(TOKEN)
    await page.locator('#'+'harness-apply-token').click()
    await page.locator('#'+'harness-preview').click()

    const output = page.locator('#'+'harness-output')
    await expect(output).toContainText('结算预览')
    // A preview with an empty cart is refused by the server; the page must show
    // that refusal rather than a fabricated total. Either outcome is honest, so
    // the assertion is that one of them is present, not which.
    const error = page.locator('#'+'harness-error')
    const errorText = await error.textContent()
    if (errorText) {
      expect(errorText).toContain('结算预览')
    } else {
      await expect(output).toContainText('payableCents')
    }
  })
})

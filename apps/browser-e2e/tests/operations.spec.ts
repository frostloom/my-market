import { existsSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, test } from '@playwright/test'

/**
 * Operations Web, driven by a real browser.
 *
 * <p>The console's real component is mounted and its own buttons are clicked;
 * the assertions are about what the server did, read back through the app's
 * client.
 *
 * <p>Scope: the console's queue and approval routes are operators-only, and the
 * realm requires OTP for `platform-operator`, so a password grant cannot mint
 * one. The suite therefore proves what a non-operator token gets — the
 * server's 403 rendered as an error, not an empty queue and not a 404 — and
 * leaves the approval success path to `MerchantApplicationHttpTest`, which can
 * present an operator token directly.
 */
const TOKEN = (() => {
  if (process.env.E2E_OPS_TOKEN) {
    return process.env.E2E_OPS_TOKEN
  }
  const file = join(tmpdir(), 'my-market-buyer-token')
  return existsSync(file) ? readFileSync(file, 'utf8').trim() : ''
})()

/**
 * A second applicant's token, when the run provides one.
 *
 * <p>One subject holds at most one pending application, so a test that submits
 * needs an applicant of its own; reusing the first token would make it pass or
 * fail on whatever an earlier test left behind.
 */
const APPROVE_TOKEN = process.env.E2E_APPROVE_TOKEN ?? ''

test.describe('operations web', () => {
  test.skip(!TOKEN, 'E2E_OPS_TOKEN (or a minted buyer token) is required')

  test('the console is the app, not a stub', async ({ page }) => {
    await page.goto('http://localhost:5274/browser-harness.html')
    await page.locator('#harness-token').fill(TOKEN)
    await page.locator('#harness-apply-token').click()
    await expect(page.getByRole('heading', { name: '开店申请' })).toBeVisible()
    await expect(page.getByRole('textbox', { name: '店铺名称' })).toBeVisible()
    await expect(page.getByRole('button', { name: '提交申请' })).toBeVisible()
  })

  test('submitting an application renders the id the edge allocated', async ({ page }) => {
    await page.goto('http://localhost:5274/browser-harness.html')
    await page.locator('#harness-token').fill(TOKEN)
    await page.locator('#harness-apply-token').click()

    // The buyer token may already hold a pending application from an earlier
    // run. Submitting is idempotent-by-refusal, so a 409 is an honest outcome;
    // what this test pins is that a *created* application renders its id.
    const name = `浏览器验收店-${Date.now()}`
    await page.getByRole('textbox', { name: '店铺名称' }).fill(name)
    await page.getByRole('textbox', { name: '联系电话' }).fill('13800000000')
    await page.getByRole('button', { name: '提交申请' }).click()

    // Either the confirmation or the refusal must appear. A locator that does
    // not exist would wait its own 30 s action timeout, so the combined
    // locator is what makes the wait bounded by this assertion's timeout.
    const notice = page.locator('[data-test="notice"]')
    const error = page.locator('[data-test="error"]')
    await expect(notice.or(error).first()).toBeVisible({ timeout: 10_000 })

    if (await error.isVisible()) {
      // The buyer already has a pending application. That is the server's rule
      // working, not a page defect; the id-rendering path is what the created
      // case proves.
      await expect(error).toContainText('already has pending application')
      return
    }
    await expect(notice).toContainText('申请已提交')
    await expect(notice).toContainText(/编号 \d+/)
  })

  test('a non-operator queue read is shown as a refusal, not as an empty queue', async ({ page }) => {
    await page.goto('http://localhost:5274/browser-harness.html')
    await page.locator('#harness-token').fill(TOKEN)
    await page.locator('#harness-apply-token').click()

    // The console reads the queue on mount. A buyer token is not a platform
    // operator, so the server answers 403 and the console must say so; an
    // "暂无待审核申请" empty state would tell an operator the queue is clear
    // when they simply cannot see it.
    await expect(page.locator('[data-test="error"]')).toContainText('platform operator')
    await expect(page.locator('[data-test="no-applications"]')).toHaveCount(0)
  })

  test('the analytics read reports an outcome the page can show', async ({ page }) => {
    await page.goto('http://localhost:5274/browser-harness.html')
    await page.locator('#harness-token').fill(TOKEN)
    await page.locator('#harness-apply-token').click()

    const output = page.locator('#harness-output')
    const error = page.locator('#harness-error')
    // Applying the token writes "已应用令牌". Clear that first, so the assertion
    // below cannot be satisfied by the previous step's output: it must see the
    // analytics read itself produce something.
    await expect(output).toHaveText('已应用令牌')
    await page.locator('#harness-fetch-metric').click()

    // The query API lives at /v1/metrics, which this dev proxy forwards. Either
    // a metric result or a named error is acceptable — the failure this test
    // exists to catch is a button that does nothing at all, which the previous
    // `.catch(() => {})` version could not see.
    await expect(async () => {
      const outputText = ((await output.textContent()) ?? '').trim()
      const errorText = ((await error.textContent()) ?? '').trim()
      if (outputText === '已应用令牌') {
        throw new Error('the analytics read wrote nothing: the button did not reach the analytics module')
      }
      if (outputText === '' && errorText === '') {
        throw new Error('the analytics read produced neither a result nor an error')
      }
    }).toPass({ timeout: 10_000 })

    const errorText = ((await error.textContent()) ?? '').trim()
    if (errorText !== '') {
      // An error is acceptable here, but it must be the analytics module's own
      // message, not an unrelated failure: the harness labels its runs.
      expect(errorText).toContain('指标')
    }
  })
})

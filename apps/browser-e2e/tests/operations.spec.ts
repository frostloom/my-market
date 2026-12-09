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
 * <p>Scope: the server exposes merchant application *submission* and platform
 * *approval* through the edge. The approve button is clicked as an applicant
 * whose token carries no platform role, so the suite proves the refusal the
 * server makes — a 403 the console renders — rather than minting an operator
 * the realm's MFA flow would not let a password grant obtain. What the button
 * does on success is covered by `MerchantApplicationHttpTest`, which can
 * present an operator token directly.
 *
 * <p>The console's later steps — product draft, submit, review — are on the
 * edge but need a shop membership; that chain is covered by the Java suites.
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
 * <p>One subject holds at most one pending application, so the approve test
 * needs an applicant of its own; reusing the first token would make it pass or
 * fail on whatever the earlier test left behind.
 */
const APPROVE_TOKEN = process.env.E2E_APPROVE_TOKEN ?? ''

test.describe('operations web', () => {
  test.skip(!TOKEN, 'E2E_OPS_TOKEN (or a minted buyer token) is required')

  test('the console is the app, not a stub', async ({ page }) => {
    await page.goto('http://localhost:5274/browser-harness.html')
    await expect(page.getByRole('heading', { name: '商家控制台' })).toBeVisible()
    await expect(page.getByRole('textbox', { name: '店铺名称' })).toBeVisible()
    await expect(page.getByRole('button', { name: '提交申请' })).toBeVisible()
  })

  test('submitting an application renders the row the edge stored', async ({ page }) => {
    await page.goto('http://localhost:5274/browser-harness.html')
    await page.locator('#harness-token').fill(TOKEN)
    await page.locator('#harness-apply-token').click()

    const name = `浏览器验收店-${Date.now()}`
    await page.getByRole('textbox', { name: '店铺名称' }).fill(name)
    await page.getByRole('textbox', { name: '联系电话' }).fill('13800000000')
    await page.getByRole('button', { name: '提交申请' }).click()

    // The console renders the server's application id and status. The id must
    // be a number the server allocated, not the em dash a bare-id body would
    // leave behind: the edge answers with the stored row, and this is the test
    // that would have caught it answering with just the id. A 401 or a schema
    // change surfaces as the console's own error line instead.
    await expect(page.getByText(/^\d+ — PENDING$/)).toBeVisible()
    await expect(page.locator('#harness-error')).toHaveText('')
    await expect(page.getByRole('button', { name: '通过审核' })).toBeVisible()
  })

  test('approving without a platform role is refused and shown, not silently dropped', async ({ page }) => {
    test.skip(!APPROVE_TOKEN, 'E2E_APPROVE_TOKEN is required: the applicant needs its own pending application')

    await page.goto('http://localhost:5274/browser-harness.html')
    await page.locator('#harness-token').fill(APPROVE_TOKEN)
    await page.locator('#harness-apply-token').click()

    // A fresh application from this run's applicant, so the approve button is
    // present regardless of what earlier runs left pending.
    await page.getByRole('textbox', { name: '店铺名称' }).fill(`审核验收店-${Date.now()}`)
    await page.getByRole('textbox', { name: '联系电话' }).fill('13800000002')
    await page.getByRole('button', { name: '提交申请' }).click()
    await expect(page.getByText(/^\d+ — PENDING$/)).toBeVisible()

    await page.getByRole('button', { name: '通过审核' }).click()

    // The applicant holds no platform role, so the edge answers 403 and the
    // console renders the server's message. Before the route existed this
    // click got a 404; the assertion is that the refusal is the authorization
    // decision, not an unmapped route.
    const error = page.locator('[data-test="error"]')
    await expect(error).toContainText('not a platform operator')
    await expect(page.getByText(/APPROVED/)).toHaveCount(0)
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

    // The query API lives at /v1/metrics, which this dev proxy does not
    // forward, so in development the honest outcome is a named error. What the
    // test proves is that the page reached the analytics module and reported
    // *something* new the operator can read — either an output line or an error
    // line. It must differ from "已应用令牌": the previous version swallowed its
    // assertion with `.catch(() => {})` and would pass even if the button did
    // nothing at all, which is exactly the broken case.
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

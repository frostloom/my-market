import { expect, test } from '@playwright/test'
import { signInWithToken } from './support'

const token = process.env.E2E_LIVE_BUYER_TOKEN ?? ''

test.describe('operations web against the live commerce stack', () => {
  test.skip(!token, 'E2E_LIVE_BUYER_TOKEN is required for the live browser flow')

  test('loads a real shop, stocks in a SKU, and reads the overview', async ({ page }) => {
    await signInWithToken(page, token)
    await page.goto('http://localhost:5274/merchant/inventory')
    await expect(page.getByRole('heading', { name: '库存与流水' })).toBeVisible()
    await expect(page.getByRole('button', { name: '选择' }).first()).toBeVisible()
    await page.getByRole('button', { name: '选择' }).first().click()
    await expect(page.getByRole('heading', { name: /SKU #\d+ 入库与流水/ })).toBeVisible()
    await page.getByLabel('入库数量').fill('2')
    await page.getByLabel('备注').fill('实时浏览器补货')
    await page.getByRole('button', { name: '确认入库' }).click()
    await expect(page.getByText('库存已入账')).toBeVisible()

    await page.goto('http://localhost:5274/merchant/overview')
    await expect(page.getByRole('heading', { name: '经营概览' })).toBeVisible()
    await expect(page.getByText('已支付订单')).toBeVisible()
  })
})

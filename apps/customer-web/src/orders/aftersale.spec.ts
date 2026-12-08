import { describe, expect, it } from 'vitest'
import { ApiClient, ApiError, type AfterSaleRequest, type Order } from '../shared/api'
import { requestAfterSale } from './aftersale'

class FakeApi extends ApiClient {
  sent: { lineId: string; quantity: number; reason: string; operationId: string }[] = []
  fail: ApiError | null = null

  override async requestAfterSale(
    lineId: string,
    quantity: number,
    reason: string,
    operationId: string,
  ): Promise<AfterSaleRequest> {
    if (this.fail) {
      throw this.fail
    }
    this.sent.push({ lineId, quantity, reason, operationId })
    return { requestId: 1, lineId: Number(lineId), status: 'REQUESTED' }
  }
}

describe('after-sale', () => {
  it('sends the quantity, reason and operation id the caller chose', async () => {
    const api = new FakeApi()
    await requestAfterSale(api, '7', 2, '屏幕有坏点', 'op-9')
    expect(api.sent).toEqual([
      { lineId: '7', quantity: 2, reason: '屏幕有坏点', operationId: 'op-9' },
    ])
  })

  it('refuses a zero quantity instead of sending it', async () => {
    const api = new FakeApi()
    await expect(requestAfterSale(api, '7', 0, 'x', 'op')).rejects.toThrow(
      'quantity must be at least 1',
    )
    expect(api.sent).toEqual([])
  })

  it('refuses a blank reason, which a merchant could not decide on', async () => {
    const api = new FakeApi()
    await expect(requestAfterSale(api, '7', 1, '   ', 'op')).rejects.toThrow('reason is required')
    expect(api.sent).toEqual([])
  })

  it('lets the server refusal reach the page', async () => {
    const api = new FakeApi()
    api.fail = new ApiError(409, '该订单未支付，无法申请售后')
    await expect(requestAfterSale(api, '7', 1, 'x', 'op')).rejects.toThrow('无法申请售后')
  })
})

// Keeps the Order import meaningful for readers comparing this file with the
// page: the after-sale action is only offered on a paid order's line.
export type _OrderShape = Order

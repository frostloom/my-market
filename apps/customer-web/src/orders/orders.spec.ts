import { describe, expect, it } from 'vitest'
import { ApiClient, type Order } from '../shared/api'
import { listMyOrders, statusLabel } from './orders'

class FakeApi extends ApiClient {
  orders: Order[] | null = []

  override async listOrders(): Promise<Order[]> {
    return this.orders as Order[]
  }
}

describe('orders', () => {
  it('returns the server order without re-sorting it', async () => {
    const api = new FakeApi()
    api.orders = [
      { orderId: '9', merchantOrderIds: [], payableCents: 1, status: 'PAID' },
      { orderId: '2', merchantOrderIds: [], payableCents: 1, status: 'PAID' },
    ]
    const listed = await listMyOrders(api)
    expect(listed.map((o) => o.orderId)).toEqual(['9', '2'])
  })

  it('treats a null list as empty rather than crashing', async () => {
    const api = new FakeApi()
    api.orders = null
    await expect(listMyOrders(api)).resolves.toEqual([])
  })

  it('labels a known status in Chinese', () => {
    expect(statusLabel('PENDING_PAYMENT')).toBe('待支付')
    expect(statusLabel('FULFILLED')).toBe('已完成')
  })

  it('shows an unknown status as itself rather than blank', () => {
    // A new server status must not render as an empty cell: the buyer would
    // see an order with no state at all.
    expect(statusLabel('REFUNDING')).toBe('REFUNDING')
  })
})

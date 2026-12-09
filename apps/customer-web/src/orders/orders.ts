/**
 * The buyer's order history.
 *
 * <p>The list is the server's, scoped to the verified subject. The page does
 * not sort by date itself: the server's order is the one the buyer is meant to
 * see, and a client-side re-sort would silently disagree with it the day the
 * server changes its mind.
 */
import { ApiClient, type Order } from '../shared/api'

export async function listMyOrders(client: ApiClient): Promise<Order[]> {
  const orders = await client.listOrders()
  return orders ?? []
}

/** The labels the page shows. An unknown status is shown as its raw value. */
export const STATUS_LABELS: Record<string, string> = {
  PENDING_PAYMENT: '待支付',
  PAID: '已支付',
  FULFILLED: '已完成',
  CANCELLED: '已取消',
}

export function statusLabel(status: string): string {
  return STATUS_LABELS[status] ?? status
}

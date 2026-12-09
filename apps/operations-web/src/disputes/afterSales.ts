/**
 * The platform's after-sale arbitration queue.
 *
 * <p>A buyer's request that no merchant has answered, and an approved refund
 * the channel has not paid, are both invisible from every other screen. This
 * page is the platform's view of those disputes: it lists them and offers the
 * one command the platform owns — executing an approved refund.
 *
 * <p>Two different guards sit on this screen and the page keeps them apart:
 * the queue is a read gated on the operator role, and the refund is a write
 * that carries the generation the row showed, so a worker that already moved
 * the refund makes this click a no-op instead of a second payment.
 *
 * <p>The request is shown as the buyer filed it — the reason and the amount
 * are the request's snapshot, not a recomputation from today's prices. An
 * operator arbitrating judges what was asked for.
 */
import { OperationsApi } from '../shared/api'

/** The three states that are still work. A result is not a dispute. */
export type AfterSaleState = 'REQUESTED' | 'REFUNDING' | 'REFUND_UNKNOWN'

/** One open after-sale request, as an operator reads it. */
export interface AfterSaleRequest {
  requestId: number
  lineId: number
  shopId: number
  subjectId: string
  productName: string
  quantity: number
  refundCents: number
  reason: string
  status: AfterSaleState
  /** The request's version; an arbitration sends it back. */
  version: number
  /** The execution lease a refund carries. */
  generation: number
  createdAt: string | null
}

export const AFTER_SALE_STATE_LABELS: Record<string, string> = {
  REQUESTED: '待商家处理',
  REFUNDING: '已同意 · 待退款',
  REFUND_UNKNOWN: '退款结果未知',
  SUCCEEDED: '已退款',
  REJECTED: '已拒绝',
  CANCELLED: '已取消',
}

/** The states the page offers as filters. */
export const OPEN_STATES: AfterSaleState[] = ['REQUESTED', 'REFUNDING', 'REFUND_UNKNOWN']

/**
 * The open requests, oldest first.
 *
 * <p>Operators only: a 403 here is the queue saying this token is not an
 * operator, not that there is nothing to arbitrate.
 */
export async function listOpenAfterSales(
  api: OperationsApi,
  state?: AfterSaleState | null,
): Promise<AfterSaleRequest[]> {
  const query = state ? `?state=${encodeURIComponent(state)}` : ''
  return (await api.get<AfterSaleRequest[]>(`/api/after-sales/queue${query}`)) ?? []
}

/**
 * Executes an approved refund.
 *
 * <p>Only a REFUNDING request can be executed, and only at the generation the
 * row showed: the generation is the worker's lease, and a stale one must not
 * submit a second time. The server is the authority on both — the page offers
 * the button only where it is meaningful, but the command is refused if the
 * row moved.
 */
export async function executeRefund(
  api: OperationsApi,
  requestId: number,
  generation: number,
): Promise<{ requestId: number; lineId: number; status: string }> {
  return api.post(`/api/after-sales/${requestId}/refund`, { generation })
}

/**
 * The platform's fulfilment queue, for the operations app.
 *
 * <p>The worker retries a unit on its own until its attempts run out; a FAILED
 * unit is then terminal and nothing looks at it again. This is the read that
 * makes those units visible, and the one command that gives one another try.
 *
 * <p>Both are platform operations: the server gates them on the
 * {@code platform-operator} role, so a 403 here means the token is not an
 * operator, not that the queue is empty.
 *
 * <p>Every retry sends the version the row showed. A stale one is refused (409)
 * rather than reviving a unit another operator already revived, so the page
 * re-reads instead of clicking through.
 */
import { OperationsApi } from '../shared/api'

/** A unit as the operator sees it. `retryable` is the server's rule, not a guess. */
export interface FulfillmentUnit {
  taskId: number
  groupId: number
  orderId: number
  lineId: number
  kind: 'AI_CREDIT' | 'SUBSCRIPTION' | 'PHYSICAL' | string
  quantity: number
  amountCents: number
  state: FulfillmentState
  attempts: number
  version: number
  nextRunAt: string | null
  leaseOwner: string | null
  leaseUntil: string | null
  lastError: string | null
  shipmentRef: string | null
  retryable: boolean
}

export type FulfillmentState =
  | 'READY'
  | 'EXECUTING'
  | 'RESULT_UNKNOWN'
  | 'SHIPPED'
  | 'DELIVERED'
  | 'CANCELLED'
  | 'FAILED'

/** The labels the queue shows; the state strings are the server's vocabulary. */
export const FULFILLMENT_STATE_LABELS: Record<string, string> = {
  READY: '待执行',
  EXECUTING: '执行中',
  RESULT_UNKNOWN: '结果未知',
  SHIPPED: '已发货',
  DELIVERED: '已交付',
  CANCELLED: '已取消',
  FAILED: '失败',
}

/** The states the page offers as filters; delivered and shipped are results. */
export const OPEN_STATES: FulfillmentState[] = ['READY', 'EXECUTING', 'RESULT_UNKNOWN', 'FAILED']

/**
 * The operator's backlog.
 *
 * <p>Without a state it is every unresolved unit — the server leaves out
 * delivered and shipped rows, which are results rather than work.
 */
export async function listQueue(
  api: OperationsApi,
  state?: FulfillmentState | null,
): Promise<FulfillmentUnit[]> {
  const query = state ? `?state=${encodeURIComponent(state)}` : ''
  return (await api.get<FulfillmentUnit[]>(`/api/fulfillment/queue${query}`)) ?? []
}

/** Puts a unit back in the queue at the version the operator read. */
export async function retryUnit(
  api: OperationsApi,
  taskId: number,
  expectedVersion: number,
): Promise<FulfillmentUnit> {
  return api.post<FulfillmentUnit>(`/api/fulfillment/${taskId}/retry`, { expectedVersion })
}

/**
 * The platform's seckill view, for the operations app.
 *
 * <p>Go runs the campaign; Trade owns the allocation and the orders it becomes.
 * These calls read Trade's half: what each allocation still has to sell, what
 * reservations became orders, and which commands the consumer refused. The one
 * command ends a campaign and returns its unsold remainder to ordinary stock.
 *
 * <p>All of them are the platform's: the server gates them on the
 * {@code platform-operator} role, so a 403 means the token is not an operator,
 * not that there is no campaign.
 */
import { OperationsApi } from '../shared/api'

/** One allocation as the operator sees it; the counters reconcile. */
export interface Campaign {
  allocationId: number
  skuId: number
  activityId: number | null
  campaignRef: string
  quantity: number
  held: number
  returned: number
  sellable: number
  reservationCount: number
  releasedCount: number
}

/** One reservation that became an order. */
export interface Reservation {
  orderId: number
  reservationId: string
  allocationId: number
  activityId: number
  skuId: number
  quantity: number
  seckillPriceCents: number
  ordinaryPriceCents: number
  released: boolean
  acceptedAt: string
  releasedAt: string | null
}

/** One message the consumer could not apply. No raw body: identity, digest, reason. */
export interface PoisonMessage {
  id: number
  topic: string
  messageId: string
  eventId: string | null
  payloadSha: string
  payloadLen: number
  reason: string
  createdAt: string
}

/** What a campaign close returned to ordinary stock. */
export interface CloseResult {
  allocationId: number
  activityId: number
  returnedQuantity: number
  closedAt: string
}

/** Allocations, optionally narrowed to one activity. */
export async function listCampaigns(
  api: OperationsApi,
  activityId?: number | null,
): Promise<Campaign[]> {
  const query = activityId != null ? `?activityId=${activityId}` : ''
  return (await api.get<Campaign[]>(`/api/seckill/campaigns${query}`)) ?? []
}

/** One allocation's reservations, newest first. */
export async function listReservations(
  api: OperationsApi,
  allocationId: number,
): Promise<Reservation[]> {
  return (
    (await api.get<Reservation[]>(`/api/seckill/campaigns/${allocationId}/reservations`)) ?? []
  )
}

/** Messages the consumer refused, newest first. */
export async function listPoison(api: OperationsApi): Promise<PoisonMessage[]> {
  return (await api.get<PoisonMessage[]>('/api/seckill/poison')) ?? []
}

/**
 * Ends a campaign: the allocation's unsold remainder becomes ordinary stock.
 *
 * <p>The activity id is the operator's own claim about what the allocation
 * serves; the server refuses a mismatch rather than returning stock another
 * campaign still needs.
 */
export async function closeCampaign(
  api: OperationsApi,
  allocationId: number,
  activityId: number,
): Promise<CloseResult> {
  return api.post<CloseResult>(`/api/seckill/campaigns/${allocationId}/close`, { activityId })
}

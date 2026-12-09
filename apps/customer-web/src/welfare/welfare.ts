/**
 * Welfare (coupons) for the customer app.
 *
 * <p>Two lists, one command. The coupons are what the buyer holds — each with
 * the instance id checkout spends — and the offers are the templates the
 * platform is running, each saying whether this buyer may claim it now. A
 * claim names the template, not an instance: the buyer is acquiring one, and
 * the server mints the instance.
 *
 * <p>Claiming is a write, and the server's claim is idempotent on the operation
 * id: the client mints one per click so a retried request claims once. The
 * module reuses the shared ApiClient; the app never grows a second HTTP layer.
 */
import { ApiClient } from '../shared/api'

/** One coupon the buyer holds. */
export interface Coupon {
  couponId: number
  status: 'AVAILABLE' | 'LOCKED' | 'REDEEMED' | 'EXPIRED' | 'VOIDED'
  title: string
}

/**
 * One template the platform offers.
 *
 * <p>{@code claimable} decides whether a button is drawn; {@code claimedBySubject}
 * is what the page says instead, because "already yours" and "sold out" are
 * different answers.
 */
export interface CouponOffer {
  templateId: number
  title: string
  discountCents: number
  claimedBySubject: boolean
  claimable: boolean
}

/** The welfare page's one read. */
export interface Welfare {
  coupons: Coupon[]
  offers: CouponOffer[]
}

/** Lists the buyer's coupons and the offers. The server scopes them to the verified subject. */
export async function listWelfare(client: ApiClient): Promise<Welfare> {
  const body = await client.get<Welfare>('/api/me/coupons')
  return { coupons: body.coupons ?? [], offers: body.offers ?? [] }
}

/**
 * Claims one instance of a template for the buyer.
 *
 * <p>The operation id is the server's idempotency key. A refusal (already
 * claimed, expired, not offered) rejects: the page shows the error instead of
 * claiming success.
 */
export async function claimCoupon(
  client: ApiClient,
  templateId: number,
  operationId: string = crypto.randomUUID(),
): Promise<Coupon> {
  return client.post<Coupon>(`/api/me/coupons/${templateId}/claim`, { operationId })
}

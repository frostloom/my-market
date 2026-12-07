/**
 * Welfare (coupons) for the customer app.
 *
 * <p>Claiming is a write, and the server's claim is idempotent on the operation
 * id: the client mints one per click so a retried request claims once. The
 * module reuses the shared ApiClient; the app never grows a second HTTP layer.
 */
import { ApiClient } from '../shared/api'

export interface Coupon {
  couponId: number
  status: 'AVAILABLE' | 'RESERVED' | 'REDEEMED' | 'EXPIRED'
  title: string
}

interface CouponList {
  coupons: Coupon[]
}

/** Lists the buyer's coupons. The server scopes them to the verified subject. */
export async function listCoupons(client: ApiClient): Promise<Coupon[]> {
  const body = await client.get<CouponList>('/api/me/coupons')
  return body.coupons ?? []
}

/**
 * Claims one coupon for the buyer.
 *
 * <p>The operation id is the server's idempotency key. A refusal (already
 * claimed, expired, not offered) rejects: the page shows the error instead of
 * claiming success.
 */
export async function claimCoupon(client: ApiClient, couponId: number): Promise<void> {
  await client.post(`/api/me/coupons/${couponId}/claim`, { operationId: crypto.randomUUID() })
}

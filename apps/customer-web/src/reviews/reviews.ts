/**
 * Reviews for the customer app.
 *
 * <p>Three reads and two writes. The buyer reads their own reviews, a shop's
 * published ones, and submits one against a delivered line. "Delivered" is the
 * server's fact — a line's `fulfilmentState` — not something the page derives
 * from an order status, because a paid order can hold one arrived parcel and
 * one still in transit.
 *
 * <p>Submitting carries an operation id: the server's command key. A retried
 * click returns the review it already wrote rather than a second opinion on one
 * purchase. The page never sends the author's subject — the server reads it
 * from the token.
 */
import { ApiClient } from '../shared/api'

/** A review's moderation state, as the server stores it. */
export type ReviewStatus =
  | 'PENDING_MODERATION'
  | 'PUBLISHED'
  | 'HIDDEN'
  | 'REJECTED'
  | 'REMOVED'

/**
 * One review as its readers see it.
 *
 * <p>There is no author id in the shape: the public listing must not publish
 * which account bought which line. `verifiedPurchase` is the server's
 * derivation from the purchase fact, so a caller cannot assert it.
 */
export interface Review {
  reviewId: number
  orderId: number
  lineId: number
  shopId: number
  rating: number
  text: string
  verifiedPurchase: boolean
  status: ReviewStatus
  merchantReply: string | null
  version: number
}

/** The buyer's own reviews, every status — a hidden one is still theirs. */
export async function listMyReviews(client: ApiClient): Promise<Review[]> {
  return (await client.get<Review[]>('/api/me/reviews')) ?? []
}

/** A shop's published reviews, as anyone signed in reads them. */
export async function listShopReviews(client: ApiClient, shopId: number): Promise<Review[]> {
  return (await client.get<Review[]>(`/api/shops/${shopId}/reviews`)) ?? []
}

/**
 * Submits a review for one of the buyer's delivered lines.
 *
 * <p>A refusal (not delivered, already reviewed, not the buyer's line) rejects
 * with the server's message; the page shows it rather than claiming success.
 */
export async function submitReview(
  client: ApiClient,
  orderId: number,
  lineId: number,
  rating: number,
  text: string,
  operationId: string = crypto.randomUUID(),
): Promise<Review> {
  return client.post<Review>(`/api/orders/${orderId}/lines/${lineId}/reviews`, {
    rating,
    text,
    operationId,
  })
}

/**
 * Withdraws one of the buyer's reviews.
 *
 * <p>`expectedVersion` is the version the page read. A stale one is refused, so
 * a withdrawal cannot overwrite a moderation decision made meanwhile.
 */
export async function withdrawReview(
  client: ApiClient,
  reviewId: number,
  expectedVersion: number,
): Promise<void> {
  await client.del<void>(`/api/reviews/${reviewId}`, { expectedVersion })
}

/** The labels the page shows. An unknown status is shown as its raw value. */
export const REVIEW_STATUS_LABELS: Record<string, string> = {
  PENDING_MODERATION: '审核中',
  PUBLISHED: '已发布',
  HIDDEN: '已隐藏',
  REJECTED: '未通过',
  REMOVED: '已删除',
}

/**
 * Review moderation for the operations app.
 *
 * <p>The platform's queue is not the merchant's. A merchant reads their own
 * shop's reviews and may reply; publishing, rejecting, hiding and removing are
 * platform decisions, and the shop cannot make them — a seller that could
 * publish its own five-star reviews would make every rating worthless.
 *
 * <p>Each command carries the version the operator read. A stale one is refused
 * (409) rather than overwriting a decision another operator made in the
 * meantime, so the page re-reads instead of clicking through.
 *
 * <p>A review carries no author id: the public shape deliberately omits which
 * account bought which line, and moderation does not need it.
 */
import { OperationsApi } from '../shared/api'

export type BuyerReviewStatus =
  | 'PENDING_MODERATION'
  | 'PUBLISHED'
  | 'HIDDEN'
  | 'REJECTED'
  | 'REMOVED'

/** The three moderation decisions the platform route accepts. */
export type ModerationAction = 'PUBLISH' | 'REJECT' | 'HIDE'

export interface BuyerReview {
  reviewId: number
  orderId: number
  lineId: number
  shopId: number
  rating: number
  text: string
  verifiedPurchase: boolean
  status: BuyerReviewStatus
  merchantReply: string | null
  version: number
}

/**
 * The platform's moderation queue: every shop's pending reviews.
 *
 * <p>This is the read that makes moderation discoverable. The per-shop queue
 * requires membership, which a platform operator does not hold; the platform
 * moderates through its own role and this endpoint is gated on it.
 */
export async function listModerationQueue(api: OperationsApi): Promise<BuyerReview[]> {
  return (await api.get<BuyerReview[]>('/api/reviews/queue')) ?? []
}

/**
 * A shop's queue, every status.
 *
 * <p>The server gates this on membership of that shop, so an operator without a
 * membership row for it gets a 403 — which is correct: the platform moderates
 * through its own role, not by reading a merchant's queue.
 */
export async function listShopQueue(api: OperationsApi, shopId: number): Promise<BuyerReview[]> {
  return (await api.get<BuyerReview[]>(`/api/shops/${shopId}/reviews/queue`)) ?? []
}

/**
 * Applies a moderation decision at the version the operator read.
 *
 * <p>The action is explicit; an unknown one is refused by the server rather
 * than defaulting to publish.
 */
export async function moderate(
  api: OperationsApi,
  reviewId: number,
  action: ModerationAction,
  expectedVersion: number,
  reason?: string,
): Promise<BuyerReview> {
  return api.post<BuyerReview>(`/api/reviews/${reviewId}/moderation`, {
    action,
    reason: reason ?? null,
    expectedVersion,
  })
}

/** The labels the queue shows. An unknown status is shown as its raw value. */
export const BUYER_REVIEW_STATUS_LABELS: Record<string, string> = {
  PENDING_MODERATION: '待审核',
  PUBLISHED: '已发布',
  HIDDEN: '已隐藏',
  REJECTED: '已驳回',
  REMOVED: '已删除',
}

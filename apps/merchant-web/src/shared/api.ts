/**
 * The merchant console's wire contract.
 *
 * <p>A merchant is a subject with shop memberships; the console never asks for
 * an id the token already carries. Every read is scoped by a shop the caller
 * belongs to, and the server refuses a shop they do not run — a refusal this
 * client surfaces rather than turning into an empty list.
 *
 * <p>The transport lives in `@my-market/web`, so this app and the two others
 * cannot grow two answers to "what does a 204 mean".
 */

import { ApiError, request } from '@my-market/web'

export { ApiError }

/** One shop the caller belongs to, with the role they hold in it. */
export interface Shop {
  shopId: number
  name: string
  status: string
  role: string
}

export type ProductStatus = 'DRAFT' | 'PENDING_REVIEW' | 'PUBLISHED' | 'DELISTED'

export interface Product {
  productId: string
  shopId: string
  name: string
  priceCents: number
  status: ProductStatus
  version: number
}

/** One line of a shop's order, with the shop's allocated share of the total. */
export interface ShopLine {
  lineId: number
  productId: number
  productName: string
  quantity: number
  unitPriceCents: number
  allocatedCents: number
  fulfilmentState: string | null
  /** The fulfilment unit's version; the hand-over command sends it back. */
  version: number
}

/** One order as it concerns the merchant's shop. */
export interface ShopOrder {
  orderId: number
  shopId: number
  status: string
  createdAt: string | null
  lines: ShopLine[]
}

export type ReviewStatus =
  | 'PENDING_MODERATION'
  | 'PUBLISHED'
  | 'HIDDEN'
  | 'REJECTED'
  | 'REMOVED'

/** A review as the shop's merchant reads it. */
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

export class MerchantApi {
  private readonly baseUrl: string

  constructor(baseUrl: string = '') {
    this.baseUrl = baseUrl
  }

  /** The shops the signed-in merchant runs. */
  async myShops(): Promise<Shop[]> {
    return request<Shop[]>(this.baseUrl, '/api/me/shops')
  }

  /** One shop's products. Membership is the server's check, not this client's. */
  async listProducts(shopId: number): Promise<Product[]> {
    return request<Product[]>(this.baseUrl, `/api/products?shopId=${shopId}`)
  }

  async createProductDraft(
    shopId: number,
    name: string,
    priceCents: number,
  ): Promise<Product> {
    return request<Product>(this.baseUrl, '/api/products', {
      method: 'POST',
      body: JSON.stringify({ shopId, name, priceCents }),
    })
  }

  async submitProduct(productId: string, expectedVersion: number): Promise<Product> {
    return request<Product>(this.baseUrl, `/api/products/${encodeURIComponent(productId)}/submit`, {
      method: 'POST',
      body: JSON.stringify({ expectedVersion }),
    })
  }

  /** A shop's orders, newest first. */
  async listOrders(shopId: number): Promise<ShopOrder[]> {
    return request<ShopOrder[]>(this.baseUrl, `/api/shops/${shopId}/orders`)
  }

  /**
   * Marks a line shipped with the merchant's waybill.
   *
   * <p>The version is the one the screen read. A stale one is refused, so two
   * people on one row cannot both hand over the same parcel.
   */
  async ship(
    shopId: number,
    orderId: number,
    lineId: number,
    trackingRef: string,
    expectedVersion: number,
  ): Promise<{ taskId: number; state: string; trackingRef: string }> {
    return request(this.baseUrl, `/api/shops/${shopId}/orders/${orderId}/lines/${lineId}/ship`, {
      method: 'POST',
      body: JSON.stringify({ trackingRef, expectedVersion }),
    })
  }

  /** The shop's review queue: every status, its merchants only. */
  async listReviews(shopId: number): Promise<Review[]> {
    return request<Review[]>(this.baseUrl, `/api/shops/${shopId}/reviews/queue`)
  }

  /** The shop's reply to a review. The version is the one the list showed. */
  async replyToReview(reviewId: number, reply: string, expectedVersion: number): Promise<Review> {
    return request<Review>(this.baseUrl, `/api/reviews/${reviewId}/reply`, {
      method: 'POST',
      body: JSON.stringify({ reply, expectedVersion }),
    })
  }
}

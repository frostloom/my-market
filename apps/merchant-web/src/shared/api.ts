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

/** One person on a shop roster. OWNER and STAFF are the server's shop roles. */
export interface ShopMember {
  subjectId: string
  role: 'OWNER' | 'STAFF'
}

export type ApplicationStatus = 'PENDING' | 'APPROVED' | 'REJECTED'

/**
 * The caller's own onboarding application.
 *
 * <p>Read from `GET /api/merchants/applications/mine`, which answers from the
 * verified subject — the console never names whose application it wants. A
 * merchant with no application and one whose application is waiting both have
 * no shops; this is the row that tells them apart.
 */
export interface MerchantApplication {
  applicationId: number
  shopName: string
  contactPhone: string
  status: ApplicationStatus
  /** The version the platform's decision is made against. */
  version: number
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

  /**
   * The caller's own onboarding application, or null when they never applied.
   *
   * <p>The server answers 204 for "none", which the shared transport returns as
   * undefined; null is the typed equivalent so the caller compares one value.
   */
  async myApplication(): Promise<MerchantApplication | null> {
    const application = await request<MerchantApplication | undefined>(
      this.baseUrl,
      '/api/merchants/applications/mine',
    )
    return application ?? null
  }

  /**
   * Applies for a shop.
   *
   * <p>The applicant is the verified token's subject; the server ignores a
   * subject in the body. One pending application per subject, so a second call
   * while one is waiting is refused with 409.
   */
  async applyAsMerchant(shopName: string, contactPhone: string): Promise<number> {
    return request<number>(this.baseUrl, '/api/merchants/applications', {
      method: 'POST',
      body: JSON.stringify({ shopName, contactPhone }),
    })
  }

  /** The owner's roster. Staff are refused by the server. */
  async listShopMembers(shopId: number): Promise<ShopMember[]> {
    return request<ShopMember[]>(this.baseUrl, `/api/shops/${shopId}/members`)
  }

  /** Adds STAFF. Ownership is minted only by platform approval. */
  async grantShopMember(shopId: number, subjectId: string): Promise<ShopMember> {
    return request<ShopMember>(this.baseUrl, `/api/shops/${shopId}/members`, {
      method: 'POST',
      body: JSON.stringify({ subjectId, role: 'STAFF' }),
    })
  }

  async revokeShopMember(shopId: number, subjectId: string): Promise<void> {
    await request<void>(
      this.baseUrl,
      `/api/shops/${shopId}/members/${encodeURIComponent(subjectId)}`,
      { method: 'DELETE' },
    )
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

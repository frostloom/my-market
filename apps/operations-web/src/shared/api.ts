/**
 * The operations app's wire contract.
 *
 * <p>Onboarding is the applicant's own action (the subject comes from the
 * verified token); approval is a platform operator's. Product review is the
 * platform's, and the merchant's product commands carry the version they read,
 * so a stale screen loses instead of overwriting.
 *
 * <p>The transport lives in `@my-market/web`: this app and customer-web must
 * not grow two answers to "what does a 204 mean".
 */

import { ApiError, request } from '@my-market/web'

export { ApiError }

export type ApplicationStatus = 'PENDING' | 'APPROVED' | 'REJECTED'

export interface MerchantApplication {
  applicationId: string
  /**
   * The applicant's realm subject.
   *
   * <p>The operator's decision is about a person: two applications can share a
   * shop name, and a phone number does not identify an account.
   */
  subjectId: string
  shopName: string
  contactPhone: string
  status: ApplicationStatus
  version: number
}

export interface ApprovedMerchant {
  applicationId: string
  merchantId: string
  shopId: string
}

export type ProductStatus = 'DRAFT' | 'PENDING_REVIEW' | 'PUBLISHED' | 'DELISTED'

/** The two decisions the review endpoint accepts. */
export type ReviewDecision = 'APPROVE' | 'REJECT'

export interface Product {
  productId: string
  shopId: string
  name: string
  priceCents: number
  status: ProductStatus
  version: number
}
/**
 * Joins a base URL and a path without doubling or dropping the separator.
 *
 * <p>The base is deployment configuration: an operator may write it with a
 * trailing slash, and a request that produced `//api/products` would 404.
 */
export class OperationsApi {
  /**
   * The API's origin.
   *
   * <p>Empty means same origin: in production the API sits behind the same
   * reverse proxy as the page. In development the edge service is a separate
   * port, so the app is built with the origin it should talk to.
   */
  private readonly baseUrl: string

  constructor(baseUrl: string = '') {
    this.baseUrl = baseUrl
  }

  /**
   * A typed GET for a domain module.
   *
   * <p>Domain modules (analytics) reuse this client rather than building their
   * own request layer: one place resolves the base URL, attaches credentials
   * and turns a non-2xx into an ApiError.
   */
  async get<T>(path: string): Promise<T> {
    return request<T>(this.baseUrl, path)
  }

  /**
   * A typed write for a domain module.
   *
   * <p>Review moderation reuses this rather than growing its own transport:
   * one place resolves the base URL, attaches credentials and turns a non-2xx
   * into an ApiError. The version in each body is the caller's, not the
   * client's — the client never invents one.
   */
  async post<T>(path: string, body?: unknown): Promise<T> {
    const init: RequestInit = { method: 'POST' }
    if (body !== undefined) {
      init.body = JSON.stringify(body)
    }
    return request<T>(this.baseUrl, path, init)
  }

  async applyAsMerchant(shopName: string, contactPhone: string): Promise<number> {
    return request<number>(this.baseUrl, '/api/merchants/applications', {
      method: 'POST',
      body: JSON.stringify({ shopName, contactPhone }),
    })
  }

  /**
   * The applications waiting for a decision.
   *
   * <p>Operators only: the server refuses anyone without the platform-operator
   * role, so a 403 here is the queue saying this caller is not an operator.
   * Each row carries the version the approval must send back.
   */
  async listApplications(): Promise<MerchantApplication[]> {
    return request<MerchantApplication[]>(this.baseUrl, '/api/merchants/applications')
  }

  /**
   * Approves an application and mints its merchant and shop.
   *
   * <p>{@code expectedVersion} is the version the queue showed. A stale one is
   * refused rather than minting a second merchant, so the operator re-reads and
   * retries instead of clicking through.
   */
  async approveApplication(applicationId: string, expectedVersion: number): Promise<ApprovedMerchant> {
    return request<ApprovedMerchant>(
      this.baseUrl,
      `/api/merchants/applications/${encodeURIComponent(applicationId)}/approve`,
      { method: 'POST', body: JSON.stringify({ expectedVersion }) },
    )
  }

  /**
   * Turns a pending application down.
   *
   * <p>Approval is not the only decision: without this a mistaken application
   * stays pending forever, and since one subject holds at most one pending
   * application, that subject can never apply again. The row is kept as
   * REJECTED on the server; this screen only asks.
   */
  async rejectApplication(applicationId: string, expectedVersion: number): Promise<void> {
    await request<void>(
      this.baseUrl,
      `/api/merchants/applications/${encodeURIComponent(applicationId)}/reject`,
      { method: 'POST', body: JSON.stringify({ expectedVersion }) },
    )
  }

  /**
   * Opens an application in a merchant's name. Operators only.
   *
   * <p>{@link #applyAsMerchant} takes the applicant from the verified token, so
   * an operator using it on the console opens an application for *themselves*.
   * Onboarding someone else needs a route that names that person, which is why
   * this one exists and why the server gates it on the operator role.
   */
  async applyForMerchant(subjectId: string, shopName: string, contactPhone: string): Promise<number> {
    return request<number>(this.baseUrl, '/api/merchants/applications/on-behalf', {
      method: 'POST',
      body: JSON.stringify({ subjectId, shopName, contactPhone }),
    })
  }

  /**
   * The products a shop already has.
   *
   * <p>The console drafts a product and then reloads; without this read the
   * draft is unreachable. Membership is checked on the server — a 403 here
   * means this token does not run that shop, not that the shop is empty.
   */
  async listProducts(shopId: string): Promise<Product[]> {
    return request<Product[]>(
      this.baseUrl,
      `/api/products?shopId=${encodeURIComponent(shopId)}`,
    )
  }

  async createProductDraft(shopId: string, name: string, priceCents: number): Promise<Product> {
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

  /**
   * Approves or rejects a product under review.
   *
   * <p>The decision is explicit rather than a boolean: a rejection is a
   * different command from an approval, and a `publish` that always sent
   * APPROVE made a rejection impossible to express. Only a platform operator
   * may call this; the server reads the role from the verified principal.
   */
  async reviewProduct(
    productId: string,
    decision: ReviewDecision,
    expectedVersion: number,
  ): Promise<Product> {
    return request<Product>(this.baseUrl, `/api/products/${encodeURIComponent(productId)}/review`, {
      method: 'POST',
      body: JSON.stringify({ decision, expectedVersion }),
    })
  }
}

/**
 * The operations app's wire contract.
 *
 * <p>Onboarding is the applicant's own action (the subject comes from the
 * verified token); approval is a platform operator's. Product review is the
 * platform's, and the merchant's product commands carry the version they read,
 * so a stale screen loses instead of overwriting.
 */

export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

export type ApplicationStatus = 'PENDING' | 'APPROVED' | 'REJECTED'

export interface MerchantApplication {
  applicationId: string
  shopName: string
  contactPhone: string
  status: ApplicationStatus
  version: number
}

export interface ApprovedMerchant {
  merchantId: string
  shopId: string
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

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(path, {
    ...init,
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', ...(init.headers ?? {}) },
  })
  if (!response.ok) {
    let message = `${path} → ${response.status}`
    try {
      const body = await response.json()
      if (body?.error?.message) {
        message = body.error.message
      } else if (typeof body?.error === 'string') {
        message = body.error
      }
    } catch {
      // Keep the status line.
    }
    throw new ApiError(response.status, message)
  }
  return (await response.json()) as T
}

export class OperationsApi {
  async applyAsMerchant(shopName: string, contactPhone: string): Promise<MerchantApplication> {
    return request<MerchantApplication>('/api/merchants/applications', {
      method: 'POST',
      body: JSON.stringify({ shopName, contactPhone }),
    })
  }

  async approveApplication(applicationId: string, expectedVersion: number): Promise<ApprovedMerchant> {
    return request<ApprovedMerchant>(
      `/api/merchants/applications/${encodeURIComponent(applicationId)}/approve`,
      { method: 'POST', body: JSON.stringify({ expectedVersion }) },
    )
  }

  async createProductDraft(shopId: string, name: string, priceCents: number): Promise<Product> {
    return request<Product>('/api/products', {
      method: 'POST',
      body: JSON.stringify({ shopId, name, priceCents }),
    })
  }

  async submitProduct(productId: string, expectedVersion: number): Promise<Product> {
    return request<Product>(`/api/products/${encodeURIComponent(productId)}/submit`, {
      method: 'POST',
      body: JSON.stringify({ expectedVersion }),
    })
  }

  async publishProduct(productId: string, expectedVersion: number): Promise<Product> {
    return request<Product>(`/api/products/${encodeURIComponent(productId)}/review`, {
      method: 'POST',
      body: JSON.stringify({ decision: 'APPROVE', expectedVersion }),
    })
  }
}

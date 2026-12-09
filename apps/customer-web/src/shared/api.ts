/**
 * The customer app's wire contract.
 *
 * <p>Types mirror the Java services' JSON: camelCase keys, integer fen for
 * every amount. The client is a class so a test can subclass it and record
 * requests; the transport itself lives in `@my-market/web`, so this app and
 * operations-web cannot grow two answers to "what does a 204 mean".
 */

import { ApiError, join, request } from '@my-market/web'

// Re-exported so a module importing the client keeps its error type.
export { ApiError }

export interface CartLine {
  lineId: string
  productName: string
  unitPriceCents: number
  quantity: number
}

export interface Cart {
  cartId: string
  lines: CartLine[]
  /** Shipping in fen; part of the payable total and not a cart line. */
  shippingCents: number
  /** The server's payable total in fen. The client never recomputes it. */
  payableCents: number
}

/** One line of an order, carrying the price it was sold at. */
export interface OrderLine {
  lineId: string
  skuId: number
  productId: number
  shopId: number
  quantity: number
  unitPriceCents: number
  /** This line's share of the payable amount, after any discount was spread. */
  allocatedCents: number
  /**
   * What was bought. Read live from the catalogue, because "SKU 11" is not an
   * answer a buyer can read; empty when the product row is gone.
   */
  productName?: string
  /**
   * The line's own fulfilment unit state, or null before one exists.
   *
   * <p>Per line, not per order: one order can hold an arrived parcel and a
   * subscription still being activated. The page draws "confirm receipt" from
   * `SHIPPED` and "write a review" from `DELIVERED`; both are refused by the
   * server in any other state, so the page does not guess.
   */
  fulfilmentState?: string | null
}

export interface Order {
  orderId: string
  merchantOrderIds: string[]
  payableCents: number
  /** The quote a payment binds to; the server refuses an attempt naming another. */
  quoteVersion?: number
  status: 'PENDING_PAYMENT' | 'PAID' | 'FULFILLED' | 'CANCELLED'
  /** When the order was written; absent on an older response shape. */
  createdAt?: string
  /** The immutable lines. Present on GET, absent from the checkout response. */
  lines?: OrderLine[]
}

export interface Product {
  productId: string
  shopId: string
  name: string
  priceCents: number
}

/**
 * One line of a priced checkout.
 *
 * <p>{@code allocatedCents} is this line's share of the payable amount after
 * the discount is spread — not its own price times quantity. The page shows
 * the server's allocation so the lines add up to the total it displays.
 */
export interface PreviewLine {
  lineId: string
  skuId: number
  productId: number
  shopId: number
  quantity: number
  unitPriceCents: number
  allocatedCents: number
}

/** A priced checkout, before the buyer confirms it. */
export interface CheckoutPreview {
  previewId: number
  /** What a confirm binds to; the server refuses a confirm naming another. */
  hash: string
  payableCents: number
  discountCents: number
  couponIds: number[]
  lines: PreviewLine[]
  /** When the quote stops being honourable. */
  expiresAt: string
}

/** An after-sale request the buyer filed. */
export interface AfterSaleRequest {
  requestId: number
  lineId: number
  status: string
}

/** Formats fen as yuan with two decimals; never floating point arithmetic. */
export function yuan(cents: number): string {
  const sign = cents < 0 ? '-' : ''
  const absolute = Math.abs(Math.trunc(cents))
  return `${sign}${Math.floor(absolute / 100)}.${String(absolute % 100).padStart(2, '0')}`
}

/**
 * The customer's API surface.
 *
 * <p>Every mutating call carries the operation id the caller chose: it is the
 * server's idempotency key, so a retried click converges instead of creating a
 * second order.
 */
export class ApiClient {
  /**
   * The API's origin.
   *
   * <p>Empty means same origin: in production the API sits behind the same
   * reverse proxy as the page. In development the trade service is a separate
   * port, so the app is built with the origin it should talk to.
   */
  private readonly baseUrl: string

  constructor(baseUrl: string = '') {
    this.baseUrl = baseUrl
  }

  /**
   * A typed GET for a domain module.
   *
   * <p>Domain modules (welfare, messaging) reuse this client rather than
   * building their own request layer: one place resolves the base URL, attaches
   * credentials and turns a non-2xx into an ApiError.
   */
  async get<T>(path: string): Promise<T> {
    return request<T>(this.baseUrl, path)
  }

  /** A typed write for a domain module. See {@link get}. */
  async post<T = void>(path: string, body?: unknown): Promise<T> {
    const init: RequestInit = { method: 'POST' }
    if (body !== undefined) {
      init.body = JSON.stringify(body)
    }
    return request<T>(this.baseUrl, path, init)
  }

  /**
   * A typed DELETE for a domain module.
   *
   * <p>The body carries the version the caller read, so a withdrawal cannot
   * overwrite a decision made since. A 204 answers `undefined`, which the
   * shared transport already handles — the caller does not parse an empty body.
   */
  async del<T = void>(path: string, body?: unknown): Promise<T> {
    const init: RequestInit = { method: 'DELETE' }
    if (body !== undefined) {
      init.body = JSON.stringify(body)
    }
    return request<T>(this.baseUrl, path, init)
  }

  async getCart(): Promise<Cart> {
    return request<Cart>(this.baseUrl, '/api/cart')
  }

  /**
   * Adds quantity of one product to the cart.
   *
   * <p>Every call mints its own operation id: the server's add is idempotent on
   * that key, so a retried request adds once. A request without a key cannot be
   * retried safely — a flaky connection and a double click both double the
   * quantity — and two adds that shared a key would make the second one a
   * silent no-op.
   */
  async addToCart(productId: string, quantity: number): Promise<Cart> {
    return request<Cart>(this.baseUrl, '/api/cart/lines', {
      method: 'POST',
      body: JSON.stringify({ productId, quantity, operationId: crypto.randomUUID() }),
    })
  }

  async checkout(cartId: string, operationId: string): Promise<Order> {
    return request<Order>(this.baseUrl, '/api/checkout', {
      method: 'POST',
      body: JSON.stringify({ cartId, operationId }),
    })
  }

  async getOrder(orderId: string): Promise<Order> {
    return request<Order>(this.baseUrl, `/api/orders/${encodeURIComponent(orderId)}`)
  }

  async listProducts(): Promise<Product[]> {
    return request<Product[]>(this.baseUrl, '/api/catalog/products')
  }

  /**
   * The buyer's orders, newest first.
   *
   * <p>The server scopes them to the verified subject; there is no buyer id in
   * the path, so a caller cannot ask for someone else's history.
   */
  async listOrders(): Promise<Order[]> {
    return request<Order[]>(this.baseUrl, '/api/orders')
  }

  /**
   * Sets a line's quantity; zero removes it.
   *
   * <p>The line's identity is its SKU — one SKU is one line — so the path
   * carries the SKU, not a separate line id.
   */
  async setCartQuantity(skuId: string, quantity: number): Promise<Cart> {
    return request<Cart>(this.baseUrl, `/api/cart/lines/${encodeURIComponent(skuId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ quantity }),
    })
  }

  /** Removes a line. Removing one that is already gone is a no-op on the server. */
  async removeCartLine(skuId: string): Promise<Cart> {
    return request<Cart>(this.baseUrl, `/api/cart/lines/${encodeURIComponent(skuId)}`, {
      method: 'DELETE',
    })
  }

  /**
   * Prices a checkout without writing it.
   *
   * <p>The response's hash is what a later confirm binds to; the page shows the
   * payable total and the discount from this answer and never recomputes them.
   * Coupon ids travel here because this is where the server settles them — the
   * discount is the server's number.
   */
  async previewCheckout(cartVersion: number | null, couponIds: number[]): Promise<CheckoutPreview> {
    const body: Record<string, unknown> = { couponIds }
    if (cartVersion !== null) {
      body.cartVersion = cartVersion
    }
    return request<CheckoutPreview>(this.baseUrl, '/api/checkout/preview', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  }

  /**
   * Requests an after-sale against one of the buyer's paid lines.
   *
   * <p>The operation id is the server's command key: a retried request returns
   * the original rather than claiming the units twice.
   */
  async requestAfterSale(
    lineId: string,
    quantity: number,
    reason: string,
    operationId: string,
  ): Promise<AfterSaleRequest> {
    return request<AfterSaleRequest>(
      this.baseUrl,
      `/api/orders/lines/${encodeURIComponent(lineId)}/after-sales`,
      { method: 'POST', body: JSON.stringify({ quantity, reason, operationId }) },
    )
  }

  /**
   * Confirms the buyer received one line's parcel.
   *
   * <p>Trade's delivery confirm, which is what makes the line reviewable. The
   * operation id is the command key: a retried confirmation returns the
   * delivery it already recorded rather than recording a second.
   */
  async confirmDelivery(
    orderId: string,
    lineId: string,
    operationId: string,
  ): Promise<{ deliveryId: number; orderId: number; lineId: number; status: string }> {
    return request(
      this.baseUrl,
      `/api/orders/${encodeURIComponent(orderId)}/lines/${encodeURIComponent(lineId)}/delivery`,
      { method: 'POST', body: JSON.stringify({ operationId }) },
    )
  }
}

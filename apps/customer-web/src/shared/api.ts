/**
 * The customer app's wire contract.
 *
 * <p>Types mirror the Java services' JSON: camelCase keys, integer fen for
 * every amount. The client is a class so a test can subclass it and record
 * requests; the app never constructs a second HTTP layer.
 */

export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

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

export interface Order {
  orderId: string
  merchantOrderIds: string[]
  payableCents: number
  /** The quote a payment binds to; the server refuses an attempt naming another. */
  quoteVersion?: number
  status: 'PENDING_PAYMENT' | 'PAID' | 'FULFILLED' | 'CANCELLED'
}

export interface Product {
  productId: string
  shopId: string
  name: string
  priceCents: number
}

/** Formats fen as yuan with two decimals; never floating point arithmetic. */
export function yuan(cents: number): string {
  const sign = cents < 0 ? '-' : ''
  const absolute = Math.abs(Math.trunc(cents))
  return `${sign}${Math.floor(absolute / 100)}.${String(absolute % 100).padStart(2, '0')}`
}

/**
 * Joins a base URL and a path without doubling or dropping the separator.
 *
 * <p>The base is deployment configuration: an operator may write it with a
 * trailing slash, and a request that produced `//api/cart` would 404.
 */
function join(baseUrl: string, path: string): string {
  if (!baseUrl) {
    return path
  }
  return `${baseUrl.replace(/\/+$/, '')}${path}`
}

async function request<T>(baseUrl: string, path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(join(baseUrl, path), {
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
      // A non-JSON error body keeps the status line as the message.
    }
    throw new ApiError(response.status, message)
  }
  // A 204 has no body; parsing it would throw on a successful write.
  if (response.status === 204) {
    return undefined as T
  }
  return (await response.json()) as T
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
}

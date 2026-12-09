/**
 * The customer app's browser-acceptance entry point.
 *
 * <p>It mounts the app's real `CheckoutFlow` component with the real `ApiClient`
 * and the real welfare module, plus a small panel that drives the flows the
 * checkout component does not render. Every call goes through the same client
 * code the shipped app uses, so a green browser test is evidence about the app
 * and not about a second, test-only HTTP layer.
 *
 * <p>Authentication: the production entry point relies on a reverse proxy that
 * injects credentials. This page accepts the buyer's bearer in a field and
 * sends it as `Authorization` on every request. That is the one difference from
 * production, and it is the difference that lets a test name a real buyer.
 */
import { createApp, h, reactive } from 'vue'
import CheckoutFlow from './checkout/CheckoutFlow.vue'
import { ApiClient, ApiError, type Cart, type Order } from './shared/api'
import { claimCoupon, listCoupons, type Coupon } from './welfare/welfare'

// A client that attaches the bearer the page was given. It subclasses the
// app's ApiClient so every typed method (getCart, checkout, ...) keeps the
// app's contract; the typed methods that call the parent's private transport
// are overridden to go through this client's token-carrying transport.
class AuthorizedClient extends ApiClient {
  private token = ''
  private originUrl = ''

  setToken(token: string) {
    this.token = token.trim()
  }

  setOrigin(url: string) {
    this.originUrl = url.replace(/\/+$/, '')
  }

  override async get<T>(path: string): Promise<T> {
    return this.requestWithToken<T>(path, { method: 'GET' })
  }

  override async post<T = void>(path: string, body?: unknown): Promise<T> {
    const init: RequestInit = { method: 'POST' }
    if (body !== undefined) {
      init.body = JSON.stringify(body)
    }
    return this.requestWithToken<T>(path, init)
  }

  // The typed methods below call the parent's private request() helper, which
  // does not know about the bearer. Re-declaring them here routes the same
  // wire contract through the token-carrying transport instead.
  override async getCart(): Promise<Cart> {
    return this.requestWithToken<Cart>('/api/cart', { method: 'GET' })
  }

  override async addToCart(productId: string, quantity: number): Promise<Cart> {
    return this.requestWithToken<Cart>('/api/cart/lines', {
      method: 'POST',
      body: JSON.stringify({ productId, quantity, operationId: crypto.randomUUID() }),
    })
  }

  override async checkout(cartId: string, operationId: string): Promise<Order> {
    return this.requestWithToken<Order>('/api/checkout', {
      method: 'POST',
      body: JSON.stringify({ cartId, operationId }),
    })
  }

  override async getOrder(orderId: string): Promise<Order> {
    return this.requestWithToken<Order>(`/api/orders/${encodeURIComponent(orderId)}`, { method: 'GET' })
  }

  private async requestWithToken<T>(path: string, init: RequestInit): Promise<T> {
    const response = await fetch(this.originUrl + path, {
      ...init,
      credentials: 'include',
      headers: {
        'Content-Type': 'application/json',
        ...(this.token ? { Authorization: `Bearer ${this.token}` } : {}),
        ...(init.headers ?? {}),
      },
    })
    if (!response.ok) {
      let message = `${path} → ${response.status}`
      try {
        const body = await response.json()
        message = body?.error?.message ?? body?.error ?? message
      } catch {
        // Non-JSON error body keeps the status line.
      }
      throw new ApiError(response.status, message)
    }
    if (response.status === 204) {
      return undefined as T
    }
    return (await response.json()) as T
  }

}

const api = new AuthorizedClient()
const operationId = crypto.randomUUID()
const state = reactive({
  token: '',
  output: '',
  error: '',
  coupons: [] as Coupon[],
})

function describe(failure: unknown): string {
  return failure instanceof ApiError ? `${failure.status}: ${failure.message}` : String(failure)
}

async function run(label: string, action: () => Promise<unknown>) {
  state.error = ''
  try {
    const result = await action()
    state.output = `${label}: ${JSON.stringify(result, null, 2)}`
  } catch (failure) {
    state.error = `${label} 失败 — ${describe(failure)}`
  }
}

const harness = {
  render() {
    return h('div', { style: 'max-width: 52rem; margin: 0 auto; padding: 1rem' }, [
      h('h1', '商城浏览器验收'),
      h('label', { style: 'display:block' }, [
        '买家令牌 ',
        h('input', {
          id: 'harness-token', 'data-test': 'harness-token',
          value: state.token,
          size: 60,
          onInput: (event: Event) => {
            state.token = (event.target as HTMLInputElement).value
          },
        }),
      ]),
      h(
        'button',
        {
          id: 'harness-apply-token', 'data-test': 'harness-apply-token',
          onClick: () => {
            api.setToken(state.token)
            state.output = '已应用令牌'
          },
        },
        '应用令牌',
      ),
      h('div', { style: 'margin:.5rem 0' }, [
        h('button', { id: 'harness-load-cart', 'data-test': 'harness-load-cart', onClick: () => run('购物车', () => api.getCart()) }, '加载购物车'),
        h('button', {
          id: 'harness-add-line', 'data-test': 'harness-add-line',
          onClick: () =>
            run('加购', () => api.addToCart('1', 1)),
        }, '加一件商品'),
        h('button', {
          id: 'harness-preview', 'data-test': 'harness-preview',
          onClick: () => run('结算预览', () => api.post('/api/checkout/preview', {})),
        }, '结算预览'),
        h('button', {
          id: 'harness-checkout', 'data-test': 'harness-checkout',
          onClick: () => run('下单', () => api.checkout('self', operationId)),
        }, '下单'),
        h('button', {
          id: 'harness-load-coupons', 'data-test': 'harness-load-coupons',
          onClick: () => run('优惠券', async () => (state.coupons = await listCoupons(api))),
        }, '加载优惠券'),
      ]),
      h('p', { id: 'harness-error', 'data-test': 'harness-error', role: 'alert', style: 'color:#b00020' }, state.error),
      h('pre', { id: 'harness-output', 'data-test': 'harness-output' }, state.output),
      h('p', { id: 'harness-coupons', 'data-test': 'harness-coupons' }, `优惠券 ${state.coupons.length} 张`),
      h(CheckoutFlow, { api, operationId: () => operationId }),
    ])
  },
}

createApp(harness).mount('#app')

// The origin is read from the same build variable the app uses.
api.setOrigin(import.meta.env.VITE_API_BASE_URL ?? '')

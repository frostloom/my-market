/**
 * The operations app's browser-acceptance entry point.
 *
 * <p>It mounts the app's real `MerchantConsole` and `OperationsApi`, plus a
 * small panel that drives the analytics read the console does not render. The
 * bearer is carried the way the customer harness carries it: the production
 * entry point relies on a reverse proxy, this page accepts the operator's token
 * in a field.
 */
import { createApp, h, reactive } from 'vue'
import MerchantConsole from './merchant/MerchantConsole.vue'
import { ApiError, OperationsApi } from './shared/api'
import { fetchMetric, METRICS, type MetricName, type MetricResult } from './analytics/analytics'

/**
 * `OperationsApi` with the bearer attached to every request.
 *
 * <p>Only the two transport methods are overridden. Every typed method on the
 * parent (apply, approve, products, review) routes through one of them, so a
 * page driven through this class exercises the app's own wire contract — it is
 * not a second HTTP layer that could drift from the shipped one.
 */
class AuthorizedApi extends OperationsApi {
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

  // The parent's typed methods call `request(baseUrl, ...)` directly, so they
  // would bypass the bearer. Re-declared against the token-carrying transport
  // with the same paths and bodies the app sends, so a page driven through
  // this class exercises the app's own wire contract.
  override async applyAsMerchant(shopName: string, contactPhone: string): Promise<number> {
    return this.requestWithToken<number>('/api/merchants/applications', {
      method: 'POST',
      body: JSON.stringify({ shopName, contactPhone }),
    })
  }

  override async listApplications() {
    return this.requestWithToken<import('./shared/api').MerchantApplication[]>('/api/merchants/applications', {
      method: 'GET',
    })
  }

  override async approveApplication(applicationId: string, expectedVersion: number) {
    return this.requestWithToken<import('./shared/api').ApprovedMerchant>(
      `/api/merchants/applications/${encodeURIComponent(applicationId)}/approve`,
      { method: 'POST', body: JSON.stringify({ expectedVersion }) },
    )
  }

  // The two routes added with the onboarding entry point. They are re-declared
  // for the same reason as the rest: the parent's typed methods call
  // `request(baseUrl, ...)` directly, which would bypass the bearer.
  override async rejectApplication(applicationId: string, expectedVersion: number) {
    return this.requestWithToken<void>(
      `/api/merchants/applications/${encodeURIComponent(applicationId)}/reject`,
      { method: 'POST', body: JSON.stringify({ expectedVersion }) },
    )
  }

  override async applyForMerchant(subjectId: string, shopName: string, contactPhone: string) {
    return this.requestWithToken<number>('/api/merchants/applications/on-behalf', {
      method: 'POST',
      body: JSON.stringify({ subjectId, shopName, contactPhone }),
    })
  }

  override async listProducts(shopId: string) {
    return this.requestWithToken<import('./shared/api').Product[]>(
      `/api/products?shopId=${encodeURIComponent(shopId)}`,
      { method: 'GET' },
    )
  }

  override async createProductDraft(shopId: string, name: string, priceCents: number) {
    return this.requestWithToken<import('./shared/api').Product>('/api/products', {
      method: 'POST',
      body: JSON.stringify({ shopId, name, priceCents }),
    })
  }

  override async submitProduct(productId: string, expectedVersion: number) {
    return this.requestWithToken<import('./shared/api').Product>(
      `/api/products/${encodeURIComponent(productId)}/submit`,
      { method: 'POST', body: JSON.stringify({ expectedVersion }) },
    )
  }

  override async reviewProduct(
    productId: string,
    decision: import('./shared/api').ReviewDecision,
    expectedVersion: number,
  ) {
    return this.requestWithToken<import('./shared/api').Product>(
      `/api/products/${encodeURIComponent(productId)}/review`,
      { method: 'POST', body: JSON.stringify({ decision, expectedVersion }) },
    )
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

const api = new AuthorizedApi()
const state = reactive({
  token: '',
  applied: false,
  output: '',
  error: '',
  metric: METRICS[0] as MetricName,
  result: null as MetricResult | null,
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
      h('h1', '商家运营浏览器验收'),
      h('label', { style: 'display:block' }, [
        '运营令牌 ',
        h('input', {
          id: 'harness-token',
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
          id: 'harness-apply-token',
          onClick: () => {
            api.setToken(state.token)
            state.output = '已应用令牌'
            // The console reads its queue on mount. Mounting it before the
            // bearer is set makes that first read 401 and leaves the page in
            // an error state no later click clears, so the console appears only
            // after the token is applied — the same order a real page gets its
            // session in.
            state.applied = true
          },
        },
        '应用令牌',
      ),
      h('div', { style: 'margin:.5rem 0' }, [
        h('label', { style: 'display:block' }, [
          '指标 ',
          h(
            'select',
            {
              id: 'harness-metric',
              value: state.metric,
              onChange: (event: Event) => {
                state.metric = (event.target as HTMLSelectElement).value as MetricName
              },
            },
            METRICS.map((name) => h('option', { value: name }, name)),
          ),
        ]),
        h(
          'button',
          {
            id: 'harness-fetch-metric',
            onClick: () =>
              run('指标', async () => {
                const to = new Date()
                const from = new Date(to.getTime() - 24 * 3600 * 1000)
                state.result = await fetchMetric(api, state.metric, from, to)
                return state.result
              }),
          },
          '读取指标',
        ),
      ]),
      h('p', { id: 'harness-error', role: 'alert', style: 'color:#b00020' }, state.error),
      h('pre', { id: 'harness-output' }, state.output),
      state.applied ? h(MerchantConsole, { api }) : null,
    ])
  },
}

createApp(harness).mount('#app')
api.setOrigin(import.meta.env.VITE_API_BASE_URL ?? '')

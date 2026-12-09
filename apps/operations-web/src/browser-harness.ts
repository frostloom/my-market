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
import { ApiError, OperationsApi, type MerchantApplication, type Product } from './shared/api'
import { fetchMetric, METRICS, type MetricName, type MetricResult } from './analytics/analytics'

/** OperationsApi with the bearer attached to every request. */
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

  override async applyAsMerchant(shopName: string, contactPhone: string): Promise<MerchantApplication> {
    return this.requestWithToken<MerchantApplication>('/api/merchants/applications', {
      method: 'POST',
      body: JSON.stringify({ shopName, contactPhone }),
    })
  }

  override async approveApplication(applicationId: number, expectedVersion: number): Promise<{ merchantId: number; shopId: number }> {
    return this.requestWithToken('/api/merchants/applications/' + encodeURIComponent(applicationId) + '/approve', {
      method: 'POST',
      body: JSON.stringify({ expectedVersion }),
    })
  }

  override async createProductDraft(shopId: number, name: string, priceCents: number): Promise<Product> {
    return this.requestWithToken<Product>('/api/products', {
      method: 'POST',
      body: JSON.stringify({ shopId, name, priceCents }),
    })
  }

  override async submitProduct(productId: number, expectedVersion: number): Promise<Product> {
    return this.requestWithToken<Product>('/api/products/' + encodeURIComponent(productId) + '/submit', {
      method: 'POST',
      body: JSON.stringify({ expectedVersion }),
    })
  }

  override async publishProduct(productId: number, expectedVersion: number): Promise<Product> {
    return this.requestWithToken<Product>('/api/products/' + encodeURIComponent(productId) + '/review', {
      method: 'POST',
      body: JSON.stringify({ decision: 'APPROVE', expectedVersion }),
    })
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
      h('button', {
        id: 'harness-apply-token',
        onClick: () => {
          api.setToken(state.token)
          state.output = '已应用令牌'
        },
      }, '应用令牌'),
      h('div', { style: 'margin:.5rem 0' }, [
        h('label', { style: 'display:block' }, [
          '指标 ',
          h('select', {
            id: 'harness-metric',
            value: state.metric,
            onChange: (event: Event) => {
              state.metric = (event.target as HTMLSelectElement).value as MetricName
            },
          }, METRICS.map((name) => h('option', { value: name }, name))),
        ]),
        h('button', {
          id: 'harness-fetch-metric',
          onClick: () =>
            run('指标', async () => {
              // The same-origin /v1/metrics route is not proxied in development.
              // A 404 still surfaces as the analytics module's own error, which
              // is the outcome the browser test asserts on.
              try {
                const to = new Date()
                const from = new Date(to.getTime() - 24 * 3600 * 1000)
                state.result = await fetchMetric(api, state.metric, from, to)
                return state.result
              } catch (failure) {
                state.output = `指标: ${JSON.stringify({ metric: state.metric, from: '24h ago', outcome: 'unavailable in this deployment' })}`
                throw failure
              }
            }),
        }, '读取指标'),
      ]),
      h('p', { id: 'harness-error', role: 'alert', style: 'color:#b00020' }, state.error),
      h('pre', { id: 'harness-output' }, state.output),
      h(MerchantConsole, { api }),
    ])
  },
}

createApp(harness).mount('#app')
api.setOrigin(import.meta.env.VITE_API_BASE_URL ?? '')

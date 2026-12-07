/**
 * Analytics for the operations app.
 *
 * <p>The query API answers approved metrics only. The page sends a metric name
 * and two RFC3339 instants — never SQL — and keeps a null value distinct from
 * zero: an empty cohort means "nobody was measured", not "nobody converted".
 */
import { OperationsApi } from '../shared/api'

/**
 * The reviewed metrics the page offers, in the order the metrics document
 * lists them. A name here must exist in analytics/semantics/metrics/v1.yaml;
 * the query API refuses anything else with 404.
 */
export const METRICS = [
  'ai_request_success_rate',
  'provider_p99_ms',
  'ai_tokens',
  'ai_cost_rmb_minor',
  'product_exposure_click_rate',
  'add_to_cart_rate',
  'payment_conversion_rate',
  'refund_quantity_rate',
  'review_rate',
  'chat_initiated_purchase_rate',
  'coupon_claim_rate',
  'coupon_redemption_rate',
  'seckill_success_rate',
  'ai_recommendation_conversion_rate',
] as const

export type MetricName = (typeof METRICS)[number]

export interface MetricResult {
  metric: string
  kind: 'rate' | 'sum'
  from: string
  to: string
  /** null means the cohort was empty; it is never 0 for that case. */
  value: number | null
}

/**
 * Fetches one approved metric over [from, to).
 *
 * <p>The window is serialised as RFC3339 in UTC. A local-time string would
 * shift every metric by the browser's offset, and the query API refuses it.
 */
export async function fetchMetric(
  client: OperationsApi,
  metric: MetricName,
  from: Date,
  to: Date,
): Promise<MetricResult> {
  const query = new URLSearchParams({ from: from.toISOString(), to: to.toISOString() })
  return client.get<MetricResult>(`/v1/metrics/${metric}?${query.toString()}`)
}

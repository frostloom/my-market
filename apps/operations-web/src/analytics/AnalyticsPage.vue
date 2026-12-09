<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { OperationsApi } from '../shared/api'
import { fetchMetric, METRICS, type MetricName, type MetricResult } from './analytics'
import { ApiError } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import { describeFailure } from '../shared/format'

/**
 * The operations dashboard.
 *
 * <p>It queries the approved catalogue only: the page sends a metric name and a
 * window, never SQL. A null value is rendered as "—" rather than 0, because the
 * query API returns null for an empty cohort and showing 0 would claim that
 * nobody converted instead of that nobody was measured.
 *
 * <p>The headline figure is the one thing on this screen that is allowed to be
 * large. The metric's own name, its window and its kind sit under it as the
 * caption, so the number is never read without the sentence that qualifies it.
 */
const props = defineProps<{ api: OperationsApi }>()

const METRIC_LABELS: Record<string, string> = {
  ai_request_success_rate: 'AI 请求成功率',
  provider_p99_ms: '供应商 P99 延迟（毫秒）',
  ai_tokens: 'AI 用量（tokens）',
  ai_cost_rmb_minor: 'AI 成本（分）',
  product_exposure_click_rate: '商品曝光点击率',
  add_to_cart_rate: '加购率',
  payment_conversion_rate: '支付转化率',
  refund_quantity_rate: '退款件数比',
  review_rate: '评价率',
  chat_initiated_purchase_rate: '客服促成购买率',
  coupon_claim_rate: '优惠券领取率',
  coupon_redemption_rate: '优惠券核销率',
  seckill_success_rate: '秒杀成功率',
  ai_recommendation_conversion_rate: 'AI 推荐转化率',
}

const metric = ref<MetricName>(METRICS[0])
const days = ref(7)
const result = ref<MetricResult | null>(null)
const error = ref('')
const busy = ref(false)
const loaded = ref(false)

const from = computed(() => {
  const end = new Date()
  end.setUTCHours(0, 0, 0, 0)
  const start = new Date(end.getTime() - days.value * 86_400_000)
  return { start, end }
})

function render(value: number | null): string {
  if (value === null) {
    return '—'
  }
  // A rate is a fraction; the metric catalogue names both kinds, so the page
  // formats by kind instead of guessing from the value's magnitude.
  return result.value?.kind === 'rate' ? `${(value * 100).toFixed(2)}%` : String(value)
}

/**
 * The window the server answered for.
 *
 * <p>Read from the response, not from what was sent: a server that echoes a
 * different window is telling the operator what was actually measured. An
 * unparseable or missing instant renders as a dash — `toISOString` throws a
 * RangeError on an invalid Date, and a throw inside the render function blanks
 * the entire page rather than costing one caption.
 */
function windowLabel(from: string, to: string): string {
  const day = (iso: string | null | undefined) => {
    if (!iso) {
      return '—'
    }
    const at = new Date(iso)
    return Number.isNaN(at.getTime()) ? '—' : at.toISOString().slice(0, 10)
  }
  return `${day(from)} 至 ${day(to)}`
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    result.value = await fetchMetric(props.api, metric.value, from.value.start, from.value.end)
    loaded.value = true
  } catch (failure) {
    result.value = null
    loaded.value = false
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '指标加载失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="analytics">
    <Feedback :error="error" />

    <div class="toolbar">
      <label class="field">
        指标
        <select v-model="metric" data-test="metric-select" @change="load">
          <option v-for="name in METRICS" :key="name" :value="name">
            {{ METRIC_LABELS[name] ?? name }}
          </option>
        </select>
      </label>
      <label class="field">
        最近天数
        <input v-model.number="days" data-test="days" type="number" min="1" max="90" />
      </label>
      <button type="button" class="btn-primary" data-test="load" :disabled="busy" @click="load">
        查询
      </button>
    </div>

    <section v-if="result" class="reading" data-test="result">
      <p class="reading__value num" data-test="value">{{ render(result.value) }}</p>
      <p class="reading__caption">
        {{ METRIC_LABELS[result.metric] ?? result.metric }}
        <span class="reading__kind">{{ result.kind === 'rate' ? '比率' : '合计' }}</span>
      </p>
      <p class="reading__window num" data-test="window">
        {{ windowLabel(result.from, result.to) }}
      </p>
      <p v-if="result.value === null" class="reading__empty">
        该时间段内没有可统计的数据，因此显示为「—」而不是 0。
      </p>
    </section>

    <p v-else-if="loaded === false && !busy && !error" class="empty">选择一个指标后查询。</p>
  </div>
</template>

<style scoped>
.analytics {
  max-width: 100%;
}

.reading {
  padding: 2rem 2rem 1.75rem;
  border-radius: var(--radius);
  background: var(--surface);
  box-shadow: var(--shadow);
}

.reading__value {
  color: var(--brand);
  font-size: 3.75rem;
  font-weight: 600;
  line-height: 1;
  letter-spacing: -0.02em;
}

.reading__caption {
  margin-top: 0.85rem;
  color: var(--ink-2);
  font-size: 14px;
}

.reading__kind {
  margin-left: 0.5rem;
  padding: 0.05em 0.55em;
  border-radius: 999px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 11.5px;
}

.reading__window {
  margin-top: 0.3rem;
  color: var(--ink-3);
  font-size: 12.5px;
}

.reading__empty {
  margin-top: 1.1rem;
  padding-top: 1.1rem;
  border-top: 1px solid var(--rule);
  color: var(--ink-2);
  font-size: 12.5px;
}
</style>

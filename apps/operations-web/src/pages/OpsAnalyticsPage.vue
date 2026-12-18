<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, StatusBadge, formatDate } from '@my-market/web-ui'
import { api } from '../api'

const fallbackMetrics = [
  'ai_request_success_rate', 'provider_p99_ms', 'ai_tokens', 'ai_cost_rmb_minor',
  'product_exposure_click_rate', 'add_to_cart_rate', 'payment_conversion_rate',
  'refund_quantity_rate', 'review_rate', 'chat_initiated_purchase_rate',
  'coupon_claim_rate', 'coupon_redemption_rate', 'seckill_success_rate',
  'ai_recommendation_conversion_rate',
]
const catalog = ref<Array<Record<string, any>>>([])
const metric = ref(fallbackMetrics[0])
const from = ref(new Date(Date.now() - 24 * 3600 * 1000).toISOString().slice(0, 16))
const to = ref(new Date().toISOString().slice(0, 16))
const dimensions = ref('')
const granularity = ref('')
const includeSampleCount = ref(true)
const loading = ref(false)
const error = ref<unknown>(null)
const result = ref<Record<string, any> | null>(null)
const metricNames = computed(() => catalog.value.length
  ? catalog.value.map((item) => String(item.name))
  : fallbackMetrics)
const currentMeta = computed(() => catalog.value.find((item) => item.name === metric.value) ?? null)

async function loadCatalog() {
  try {
    const response = (await api.analyticsCatalog()) as { metrics?: Array<Record<string, any>> }
    catalog.value = response.metrics ?? []
  } catch {
    catalog.value = []
  }
}
async function query() {
  loading.value = true
  error.value = null
  result.value = null
  try {
    const fromIso = new Date(from.value).toISOString()
    const toIso = new Date(to.value).toISOString()
    result.value = (await api.analyticsMetric(metric.value, {
      from: fromIso,
      to: toIso,
      dimensions: dimensions.value.trim() || undefined,
      granularity: dimensions.value.trim() ? undefined : granularity.value || undefined,
      sample_count: includeSampleCount.value ? '1' : undefined,
    })) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
watch(dimensions, (value) => {
  if (value.trim()) granularity.value = ''
})
onMounted(async () => {
  await loadCatalog()
  await query()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>经营分析</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <section class="panel">
    <div class="field-row">
      <label class="field"><span>指标</span>
        <select v-model="metric">
          <option v-for="name in metricNames" :key="name" :value="name">
            {{ catalog.find((item) => item.name === name)?.label ?? name }}
          </option>
        </select>
      </label>
      <label class="field"><span>开始时间</span><input v-model="from" type="datetime-local" /></label>
      <label class="field"><span>结束时间</span><input v-model="to" type="datetime-local" /></label>
      <label class="field"><span>维度（逗号分隔）</span><input v-model="dimensions" placeholder="shop_id,product_id" /></label>
      <label class="field"><span>时间序列</span>
        <select v-model="granularity" :disabled="Boolean(dimensions.trim())">
          <option value="">不分桶</option>
          <option value="day">按日</option>
          <option value="hour">按小时</option>
        </select>
      </label>
      <label class="row"><input v-model="includeSampleCount" type="checkbox" /> <span>返回样本量</span></label>
      <button class="btn" :disabled="loading || !metric" @click="query">{{ loading ? '查询中…' : '查询' }}</button>
    </div>
    <p v-if="currentMeta" class="muted mt">
      {{ currentMeta.label }} · {{ currentMeta.description }} · 单位 {{ currentMeta.unit }}
      · 样本量口径：{{ currentMeta.sample_count_rule }}
      <StatusBadge :status="currentMeta.quality" :label="currentMeta.quality === 'provisional' ? '数据暂定' : '数据稳定'" />
    </p>
  </section>
  <section v-if="result" class="metrics">
    <div class="grid" style="--n: 3">
      <div class="stat"><small>指标</small><div class="num" style="font-size:20px">{{ result.label || result.metric }}</div></div>
      <div class="stat"><small>时间窗口</small><small>{{ formatDate(result.from) }} — {{ formatDate(result.to) }}</small></div>
      <div class="stat"><small>数据质量 / 样本量</small>
        <small>{{ result.quality || '-' }} / {{ result.sample_count ?? '-' }}</small>
      </div>
    </div>
  </section>
  <section v-if="result" class="panel">
    <template v-if="result.timeseries">
      <h3>时间序列（{{ result.granularity }}）</h3>
      <EmptyState v-if="!result.timeseries.length" title="窗口内没有分桶" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>开始</th><th>结束</th><th>值</th><th>样本量</th></tr></thead>
          <tbody>
            <tr v-for="point in result.timeseries" :key="`${point.from}-${point.to}`">
              <td>{{ formatDate(point.from) }}</td>
              <td>{{ formatDate(point.to) }}</td>
              <td>{{ point.value ?? '-' }}</td>
              <td>{{ point.sample_count ?? '-' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
    <template v-else-if="result.groups?.length">
      <h3>分组结果</h3>
      <div class="scroll mt">
        <table>
          <thead><tr><th>维度</th><th>值</th><th>样本量</th></tr></thead>
          <tbody>
            <tr v-for="(group, index) in result.groups" :key="index">
              <td>{{ Object.entries(group.dimensions ?? {}).map(([key, value]) => `${key}=${value}`).join(', ') }}</td>
              <td>{{ group.value ?? '-' }}</td>
              <td>{{ group.sample_count ?? '-' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
    <template v-else>
      <h3>指标值</h3>
      <div class="num">{{ result.value ?? '-' }}</div>
      <small class="muted">样本量 {{ result.sample_count ?? '-' }} · 数据质量 {{ result.quality || '-' }}</small>
    </template>
  </section>
</template>

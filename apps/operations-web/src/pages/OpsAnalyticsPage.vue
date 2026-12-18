<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ErrorNotice, formatDate } from '@my-market/web-ui'
import { api } from '../api'

const metrics = [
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
]
const metric = ref(metrics[0])
const from = ref(new Date(Date.now() - 24 * 3600 * 1000).toISOString().slice(0, 16))
const to = ref(new Date().toISOString().slice(0, 16))
const dimensions = ref('')
const loading = ref(false)
const error = ref<unknown>(null)
const result = ref<Record<string, any> | null>(null)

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
    })) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
onMounted(query)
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
          <option v-for="name in metrics" :key="name" :value="name">{{ name }}</option>
        </select>
      </label>
      <label class="field"><span>开始时间</span><input v-model="from" type="datetime-local" /></label>
      <label class="field"><span>结束时间</span><input v-model="to" type="datetime-local" /></label>
      <label class="field"><span>维度（逗号分隔）</span><input v-model="dimensions" placeholder="shop_id,product_id" /></label>
      <button class="btn" :disabled="loading || !metric" @click="query">{{ loading ? '查询中…' : '查询' }}</button>
    </div>
  </section>
  <section v-if="result" class="metrics">
    <div class="grid" style="--n: 2">
      <div class="stat"><small>指标</small><div class="num" style="font-size:20px">{{ result.metric }}</div></div>
      <div class="stat"><small>时间窗口</small><small>{{ formatDate(result.from) }} — {{ formatDate(result.to) }}</small></div>
    </div>
  </section>
  <section v-if="result" class="panel">
    <template v-if="result.groups?.length">
      <h3>分组结果</h3>
      <div class="scroll mt">
        <table>
          <thead><tr><th>维度</th><th>值</th></tr></thead>
          <tbody>
            <tr v-for="(group, index) in result.groups" :key="index">
              <td>{{ Object.entries(group.dimensions ?? {}).map(([key, value]) => `${key}=${value}`).join(', ') }}</td>
              <td>{{ group.value ?? '-' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
    <template v-else>
      <h3>指标值</h3>
      <div class="num">{{ result.value ?? '-' }}</div>
    </template>
  </section>
</template>

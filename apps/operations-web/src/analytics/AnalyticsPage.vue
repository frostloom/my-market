<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { OperationsApi } from '../shared/api'
import { fetchMetric, METRICS, type MetricName, type MetricResult } from './analytics'
import { ApiError } from '../shared/api'

/**
 * The operations dashboard.
 *
 * <p>It queries the approved catalogue only: the page sends a metric name and a
 * window, never SQL. A null value is rendered as "—" rather than 0, because the
 * query API returns null for an empty cohort and showing 0 would claim that
 * nobody converted instead of that nobody was measured.
 */
const props = defineProps<{ api: OperationsApi }>()

const metric = ref<MetricName>(METRICS[0])
const days = ref(7)
const result = ref<MetricResult | null>(null)
const error = ref('')
const busy = ref(false)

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

async function load() {
  error.value = ''
  busy.value = true
  try {
    result.value = await fetchMetric(props.api, metric.value, from.value.start, from.value.end)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '指标加载失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="analytics">
    <h1>经营分析</h1>

    <label>
      指标
      <select v-model="metric" data-test="metric-select" @change="load">
        <option v-for="name in METRICS" :key="name" :value="name">{{ name }}</option>
      </select>
    </label>

    <label>
      最近天数
      <input v-model.number="days" data-test="days" type="number" min="1" max="90" />
    </label>

    <button type="button" data-test="load" :disabled="busy" @click="load">查询</button>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>

    <section v-if="result" data-test="result">
      <p data-test="value">{{ render(result.value) }}</p>
      <p data-test="window">{{ result.from }} — {{ result.to }}</p>
    </section>
  </main>
</template>

<style scoped>
.analytics {
  max-width: 40rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

label {
  display: block;
  margin: 0.5rem 0;
}

[data-test='value'] {
  font-size: 2rem;
  font-variant-numeric: tabular-nums;
}
</style>

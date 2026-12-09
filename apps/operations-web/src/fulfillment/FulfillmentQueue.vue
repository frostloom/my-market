<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import {
  FULFILLMENT_STATE_LABELS,
  OPEN_STATES,
  listQueue,
  retryUnit,
  type FulfillmentState,
  type FulfillmentUnit,
} from './fulfillment'

/**
 * The platform's fulfilment queue.
 *
 * <p>What the worker stopped on. A unit that exhausted its attempts is FAILED
 * and the worker never revisits it; without this page it is invisible, and an
 * AI grant that never reached Billing or a parcel whose carrier refused sits in
 * the table with no reader.
 *
 * <p>Retrying is the platform's call, not the merchant's: a second attempt at a
 * grant or a shipment is a decision about money or goods. The page sends the
 * version the row showed, so a stale screen loses and re-reads rather than
 * reviving a unit another operator already revived.
 */
const props = defineProps<{ api: OperationsApi }>()

const units = ref<FulfillmentUnit[]>([])
const filter = ref<FulfillmentState | null>(null)
const error = ref('')
const notice = ref('')
const busy = ref(false)
/**
 * Whether the queue read has answered.
 *
 * <p>Without it the page says "暂无待处理" while the request is in flight, and —
 * worse — says it when the read failed. An empty queue and an unreachable one
 * are different answers.
 */
const loaded = ref(false)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError ? failure.message : fallback
}

function yuan(cents: number): string {
  return (cents / 100).toFixed(2)
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    units.value = await listQueue(props.api, filter.value)
    loaded.value = true
  } catch (failure) {
    units.value = []
    loaded.value = false
    error.value = message(failure, '履约队列加载失败')
  } finally {
    busy.value = false
  }
}

async function filterBy(state: FulfillmentState | null) {
  filter.value = state
  await load()
}

async function retry(unit: FulfillmentUnit) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await retryUnit(props.api, unit.taskId, unit.version)
    notice.value = `任务 ${unit.taskId} 已重新排队`
    await load()
  } catch (failure) {
    error.value = message(failure, '重试失败')
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="fulfillment">
    <h1>履约队列</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <nav class="filters">
      <button
        type="button"
        data-test="filter-all"
        :aria-current="filter === null ? 'page' : undefined"
        :disabled="busy"
        @click="filterBy(null)"
      >
        全部未完成
      </button>
      <button
        v-for="state in OPEN_STATES"
        :key="state"
        type="button"
        :data-test="`filter-${state}`"
        :aria-current="filter === state ? 'page' : undefined"
        :disabled="busy"
        @click="filterBy(state)"
      >
        {{ FULFILLMENT_STATE_LABELS[state] }}
      </button>
    </nav>

    <p v-if="loaded && units.length === 0 && !busy" data-test="no-units">暂无待处理的履约任务</p>

    <ul>
      <li v-for="unit in units" :key="unit.taskId" :data-test="`unit-${unit.taskId}`">
        <span data-test="unit-kind">{{ unit.kind }}</span>
        <span data-test="unit-order">订单 {{ unit.orderId }} / 行 {{ unit.lineId }}</span>
        <span data-test="unit-amount">¥{{ yuan(unit.amountCents) }}</span>
        <span data-test="unit-state">{{ FULFILLMENT_STATE_LABELS[unit.state] ?? unit.state }}</span>
        <span data-test="unit-attempts">第 {{ unit.attempts }} 次</span>
        <span v-if="unit.lastError" data-test="unit-error">{{ unit.lastError }}</span>
        <span v-if="unit.shipmentRef" data-test="unit-tracking">{{ unit.shipmentRef }}</span>
        <button
          v-if="unit.retryable"
          type="button"
          :data-test="`retry-${unit.taskId}`"
          :disabled="busy"
          @click="retry(unit)"
        >
          重试
        </button>
      </li>
    </ul>
  </main>
</template>

<style scoped>
.fulfillment {
  max-width: 56rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

.filters {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem;
  margin-bottom: 1rem;
}

.filters button[aria-current='page'] {
  font-weight: 600;
  text-decoration: underline;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}
</style>

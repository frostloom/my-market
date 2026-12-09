<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { money, timestamp, describeFailure } from '../shared/format'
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
 *
 * <p>FAILED and RESULT_UNKNOWN are coloured differently on purpose. FAILED is
 * an answer — the worker will not try again — while RESULT_UNKNOWN is a
 * question the worker is still backing off on. An operator treats them
 * differently, so the row must not look the same.
 */
const props = defineProps<{ api: OperationsApi }>()

const TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  READY: 'slate',
  EXECUTING: 'amber',
  RESULT_UNKNOWN: 'amber',
  FAILED: 'seal',
  SHIPPED: 'pine',
  DELIVERED: 'pine',
  CANCELLED: 'slate',
}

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

const failedCount = computed(() => units.value.filter((unit) => unit.state === 'FAILED').length)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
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
  <div class="fulfillment">
    <Feedback :error="error" :notice="notice" />

    <div class="toolbar">
      <div class="filters" role="group" aria-label="按状态筛选">
        <button
          type="button"
          :class="filter === null ? 'btn-primary' : 'btn-quiet'"
          data-test="filter-all"
          :aria-pressed="filter === null"
          :disabled="busy"
          @click="filterBy(null)"
        >
          全部未完成
        </button>
        <button
          v-for="state in OPEN_STATES"
          :key="state"
          type="button"
          :class="filter === state ? 'btn-primary' : 'btn-quiet'"
          :data-test="`filter-${state}`"
          :aria-pressed="filter === state"
          :disabled="busy"
          @click="filterBy(state)"
        >
          {{ FULFILLMENT_STATE_LABELS[state] }}
        </button>
      </div>
      <button type="button" class="btn-quiet refresh" :disabled="busy" @click="load">刷新</button>
      <span v-if="failedCount > 0" class="attention">
        {{ failedCount }} 个任务已失败，需要人工处理
      </span>
    </div>

    <p v-if="loaded && units.length === 0 && !busy" class="empty" data-test="no-units">
      暂无待处理的履约任务
      <span class="empty__hint">已交付和已发货的任务是结果，不在这里。</span>
    </p>

    <div v-else-if="units.length > 0" class="table-wrap">
      <table class="table">
        <thead>
          <tr>
            <th>任务</th>
            <th>类型</th>
            <th>订单·行</th>
            <th class="is-num">金额</th>
            <th>状态</th>
            <th class="is-num">尝试</th>
            <th>最近错误</th>
            <th class="is-actions">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="unit in units" :key="unit.taskId" :data-test="`unit-${unit.taskId}`">
            <td class="num is-id">{{ unit.taskId }}</td>
            <td data-test="unit-kind">{{ unit.kind }}</td>
            <td class="num is-id" data-test="unit-order">
              {{ unit.orderId }}·{{ unit.lineId }}
            </td>
            <td class="is-num" data-test="unit-amount">¥{{ money(unit.amountCents) }}</td>
            <td data-test="unit-state">
              <StatusPill
                :label="FULFILLMENT_STATE_LABELS[unit.state] ?? unit.state"
                :tone="TONES[unit.state] ?? 'slate'"
              />
            </td>
            <td class="is-num" data-test="unit-attempts">{{ unit.attempts }}</td>
            <td class="is-wrap is-muted error" data-test="unit-error">
              <span v-if="unit.lastError">{{ unit.lastError }}</span>
              <span v-else class="none">—</span>
              <span v-if="unit.shipmentRef" class="tracking num" data-test="unit-tracking">
                运单 {{ unit.shipmentRef }}
              </span>
            </td>
            <td class="is-actions">
              <button
                v-if="unit.retryable"
                type="button"
                class="btn-primary"
                :data-test="`retry-${unit.taskId}`"
                :disabled="busy"
                @click="retry(unit)"
              >
                重试
              </button>
              <span v-else class="none">—</span>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<style scoped>
.fulfillment {
  max-width: 80rem;
}

.filters {
  display: flex;
  flex-wrap: wrap;
  gap: 0.35rem;
}

.refresh {
  margin-left: auto;
}

.attention {
  flex-basis: 100%;
  color: var(--seal);
  font-size: 12px;
}

.none {
  color: var(--ink-3);
}

/*
 * The error text is the one column allowed to give up width: it is prose, and
 * the same information is in the retry button and the state pill. A fixed
 * minimum here was what pushed the action column past the right edge.
 */
.error {
  min-width: 0;
  max-width: 18rem;
  overflow-wrap: anywhere;
}

.tracking {
  display: block;
  margin-top: 0.15rem;
  color: var(--ink-2);
  font-size: 12px;
}
</style>

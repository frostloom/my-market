<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { describeFailure, money, timestamp } from '../shared/format'
import {
  AFTER_SALE_STATE_LABELS,
  OPEN_STATES,
  executeRefund,
  listOpenAfterSales,
  type AfterSaleRequest,
  type AfterSaleState,
} from './afterSales'

/**
 * The platform's after-sale arbitration queue.
 *
 * <p>Three parties share one request and the screen keeps them apart. The buyer
 * filed it, the merchant answers it, and the platform moves the money — but
 * only for a request the merchant already approved. A request nobody answered
 * is shown with its wait, because that is the dispute an operator has to chase;
 * one that is approved but unpaid is shown with its execute button, because the
 * channel's silence is the failure the platform owns.
 *
 * <p>The row is the buyer's snapshot: the reason and the amount are what was
 * asked for, not a recomputation. The execute command carries the generation
 * the row showed, so a worker that already paid makes the click a no-op.
 *
 * <p>A 403 is not an empty queue. It means this token is not an operator, and
 * the page says so rather than showing "nothing to arbitrate".
 */
const props = defineProps<{ api: OperationsApi }>()

const TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  REQUESTED: 'seal',
  REFUNDING: 'amber',
  REFUND_UNKNOWN: 'seal',
  SUCCEEDED: 'pine',
  REJECTED: 'slate',
  CANCELLED: 'slate',
}

const requests = ref<AfterSaleRequest[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const loaded = ref(false)
const filter = ref<AfterSaleState | ''>('')

const waiting = computed(
  () => requests.value.filter((r) => r.status === 'REQUESTED').length,
)
const payable = computed(
  () => requests.value.filter((r) => r.status === 'REFUNDING' || r.status === 'REFUND_UNKNOWN').length,
)

async function load() {
  error.value = ''
  busy.value = true
  try {
    requests.value = await listOpenAfterSales(props.api, filter.value || null)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    requests.value = []
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '售后队列加载失败'
  } finally {
    busy.value = false
  }
}

async function refund(request: AfterSaleRequest) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await executeRefund(props.api, request.requestId, request.generation)
    notice.value = `售后 ${request.requestId} 已提交退款`
    await load()
  } catch (failure) {
    const text = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '退款执行失败'
    // The queue read clears the banner at its top; a stale row is the common
    // refusal, and the re-read is what makes the next click right.
    if (failure instanceof ApiError && failure.status === 409) {
      await load()
    }
    error.value = text
  } finally {
    busy.value = false
  }
}

function choose(value: string) {
  filter.value = value as AfterSaleState | ''
  load()
}

onMounted(load)
</script>

<template>
  <div class="disputes">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>售后仲裁</h1>
      <span v-if="loaded && waiting > 0" class="head__count">
        {{ waiting }} 笔待商家处理
      </span>
      <span v-if="loaded && payable > 0" class="head__count head__count--payable">
        {{ payable }} 笔待退款
      </span>
      <label class="field filter">
        状态
        <select data-test="state-filter" :value="filter" @change="choose(($event.target as HTMLSelectElement).value)">
          <option value="">全部未结</option>
          <option v-for="state in OPEN_STATES" :key="state" :value="state">
            {{ AFTER_SALE_STATE_LABELS[state] }}
          </option>
        </select>
      </label>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <p v-if="loaded && requests.length === 0 && !busy" class="empty" data-test="no-disputes">
      暂无未结的售后
      <span class="empty__hint">买家申请售后、或商家同意后待退款时，会出现在这里。</span>
    </p>

    <div v-else-if="requests.length > 0" class="table-wrap">
      <table class="table">
        <thead>
          <tr>
            <th>售后</th>
            <th>商品</th>
            <th>买家与理由</th>
            <th class="is-num">退款</th>
            <th>状态</th>
            <th class="is-actions">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="request in requests" :key="request.requestId" data-test="dispute">
            <td class="is-id" data-test="dispute-id">
              #{{ request.requestId }}
              <span class="sub">店铺 {{ request.shopId }} · 行 {{ request.lineId }}</span>
              <span class="sub num" data-test="dispute-time">{{ timestamp(request.createdAt) }}</span>
            </td>
            <td class="is-wrap" data-test="dispute-product">
              {{ request.productName || `商品行 ${request.lineId}` }}
              <span class="sub">× {{ request.quantity }}</span>
            </td>
            <td class="is-wrap" data-test="dispute-reason">
              {{ request.reason }}
              <span class="sub">{{ request.subjectId }}</span>
            </td>
            <td class="is-num price" data-test="dispute-amount">¥{{ money(request.refundCents) }}</td>
            <td data-test="dispute-status">
              <StatusPill
                :label="AFTER_SALE_STATE_LABELS[request.status] ?? request.status"
                :tone="TONES[request.status] ?? 'slate'"
              />
            </td>
            <td class="is-actions">
              <button
                v-if="request.status === 'REFUNDING' || request.status === 'REFUND_UNKNOWN'"
                type="button"
                class="btn-primary"
                :data-test="`refund-${request.requestId}`"
                :disabled="busy"
                @click="refund(request)"
              >
                {{ request.status === 'REFUND_UNKNOWN' ? '重试退款' : '执行退款' }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<style scoped>
.disputes {
  max-width: 100%;
}

.head {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0.75rem;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.head__count {
  padding: 0.05em 0.6em;
  border-radius: 999px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 12px;
}

.head__count--payable {
  background: rgba(250, 140, 22, 0.12);
  color: var(--amber);
}

.filter {
  margin-left: auto;
}

.filter select {
  height: 32px;
}

.head .btn-quiet {
  margin-left: 0;
}

.sub {
  display: block;
  margin-top: 0.15rem;
  color: var(--ink-3);
  font-size: 11.5px;
  font-weight: 400;
}

/*
 * The table has six columns of short facts; below a desktop width it scrolls
 * rather than squeezing the reason into a two-character column. The wrapper's
 * own overflow-x does the scrolling, so the page never widens.
 */
.table {
  min-width: 52rem;
}

.table .price {
  color: var(--brand);
  font-weight: 600;
}

/*
 * Below a phone width a sideways-scrolling table hides the reason, the amount
 * and the one button this page exists for. Each request becomes a small card
 * instead, with the money and the action on the same line.
 */
@media (max-width: 720px) {
  .table {
    min-width: 0;
  }

  .table thead {
    display: none;
  }

  .table,
  .table tbody,
  .table tr,
  .table td {
    display: block;
  }

  .table tr {
    display: grid;
    grid-template-columns: 1fr auto;
    grid-template-areas:
      'id id'
      'product product'
      'reason reason'
      'amount status'
      'actions actions';
    gap: 0.45rem 0.75rem;
    padding: 0.85rem 0.9rem;
    border-bottom: 1px solid var(--rule);
  }

  .table tbody tr:last-child {
    border-bottom: none;
  }

  .table td {
    padding: 0;
    border: none;
  }

  .table td:nth-child(1) {
    grid-area: id;
  }

  .table td:nth-child(2) {
    grid-area: product;
  }

  .table td:nth-child(3) {
    grid-area: reason;
  }

  .table td:nth-child(4) {
    grid-area: amount;
    text-align: left;
  }

  .table td:nth-child(5) {
    grid-area: status;
    justify-self: end;
  }

  .table td:nth-child(6) {
    grid-area: actions;
    text-align: right;
  }
}
</style>

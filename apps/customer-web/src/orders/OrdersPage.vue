<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError, yuan, type Order, type OrderLine } from '../shared/api'
import { listMyOrders, statusLabel } from './orders'
import { requestAfterSale } from './aftersale'
import Feedback from '../shared/Feedback.vue'
import ProductArt from '../shared/ProductArt.vue'
import StatusPill from '../shared/StatusPill.vue'

/**
 * The buyer's orders, with the after-sale, confirm-receipt and review actions.
 *
 * <p>Each action is drawn from the line's own `fulfilmentState`, which is the
 * server's fact about that unit — not the order's status. An order can hold one
 * parcel that arrived and one still in transit, and a page that keyed the
 * review button off "order is paid" would offer it for goods the buyer has not
 * received. The server refuses that anyway; the page should not invite it.
 *
 * <p>The after-sale button appears only on a line of a paid order, because that
 * is the server's precondition: requesting one against an unpaid line is
 * refused. The page does not decide whether a particular line is still
 * refundable — it sends the request and shows the server's answer, including a
 * refusal.
 */
const props = defineProps<{
  api: ApiClient
  operationId: () => string
}>()

const emit = defineEmits<{ review: [] }>()

const orders = ref<Order[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
/** Whether the read has answered. An unreachable history is not an empty one. */
const loaded = ref(false)

const STATUS_TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING_PAYMENT: 'seal',
  PAID: 'amber',
  FULFILLED: 'pine',
  CANCELLED: 'slate',
}

/** The line's own state, as the buyer reads it. */
const LINE_LABELS: Record<string, string> = {
  READY: '待发货',
  EXECUTING: '发货中',
  RESULT_UNKNOWN: '发货确认中',
  FAILED: '发货异常',
  SHIPPED: '已发货',
  DELIVERED: '已收货',
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    orders.value = await listMyOrders(props.api)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '订单加载失败'
  } finally {
    busy.value = false
  }
}

async function requestRefund(order: Order, lineId: string) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    const request = await requestAfterSale(props.api, lineId, 1, 'buyer requested', props.operationId())
    notice.value = `退款申请已提交（${request.status}），等待商家处理`
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '退款申请失败'
  } finally {
    busy.value = false
  }
}

/**
 * Confirms one line's parcel arrived.
 *
 * <p>Reloads afterwards: the line's state is the server's, and the review
 * action only appears once it says DELIVERED. Updating the row locally would
 * let the page and the server disagree about whether a review would be
 * accepted.
 */
async function confirmReceipt(order: Order, line: OrderLine) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await props.api.confirmDelivery(order.orderId, line.lineId, props.operationId())
    notice.value = '已确认收货，现在可以评价'
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '确认收货失败'
  } finally {
    busy.value = false
  }
}

/** Whether the buyer may write a review for this line. */
function reviewable(line: OrderLine): boolean {
  return line.fulfilmentState === 'DELIVERED'
}

/** Whether there is a parcel to confirm. */
function confirmable(line: OrderLine): boolean {
  return line.fulfilmentState === 'SHIPPED'
}

/** Whether the line may still be sent to after-sale. */
function refundable(order: Order): boolean {
  return order.status === 'PAID' || order.status === 'FULFILLED'
}

onMounted(load)
</script>

<template>
  <div class="orders">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>我的订单</h1>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <p v-if="!loaded && !busy && !error" class="empty">正在读取订单…</p>

    <p v-else-if="loaded && orders.length === 0 && !busy" class="empty" data-test="no-orders">
      暂无订单
      <span class="empty__hint">去商品页下一单，订单会出现在这里。</span>
    </p>

    <section v-for="order in orders" :key="order.orderId" class="order" data-test="order">
      <header class="order__head">
        <span class="order__id num">订单 {{ order.orderId }}</span>
        <StatusPill
          data-test="status"
          :label="statusLabel(order.status)"
          :tone="STATUS_TONES[order.status] ?? 'slate'"
        />
        <span class="order__total num" data-test="payable">¥{{ yuan(order.payableCents) }}</span>
      </header>

      <ul v-if="order.lines?.length" class="lines">
        <li v-for="line in order.lines" :key="line.lineId" class="line" data-test="order-line">
          <ProductArt
            :name="line.productName || `SKU ${line.skuId}`"
            :id="String(line.lineId)"
            size="row"
          />
          <div class="line__body">
            <p class="line__name">
              {{ line.productName || `SKU ${line.skuId}` }}
              <span class="line__qty">× {{ line.quantity }}</span>
            </p>
            <p class="line__meta num">¥{{ yuan(line.allocatedCents) }}</p>
            <p v-if="line.fulfilmentState" class="line__state">
              {{ LINE_LABELS[line.fulfilmentState] ?? line.fulfilmentState }}
            </p>
          </div>
          <div class="line__actions">
            <button
              v-if="confirmable(line)"
              type="button"
              class="btn-primary"
              :data-test="`confirm-${line.lineId}`"
              :disabled="busy"
              @click="confirmReceipt(order, line)"
            >
              确认收货
            </button>
            <button
              v-if="reviewable(line)"
              type="button"
              class="btn-primary"
              :data-test="`review-${line.lineId}`"
              :disabled="busy"
              @click="emit('review')"
            >
              评价
            </button>
            <button
              v-if="refundable(order)"
              type="button"
              class="btn-quiet is-seal"
              :data-test="`refund-${line.lineId}`"
              :disabled="busy"
              @click="requestRefund(order, line.lineId)"
            >
              申请退款
            </button>
          </div>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.orders {
  max-width: 56rem;
}

.head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.order {
  margin-bottom: 0.9rem;
  border-radius: var(--radius);
  background: var(--surface);
}

.order__head {
  display: flex;
  align-items: center;
  gap: 0.75rem;
  padding: 0.8rem 1.1rem;
  border-bottom: 1px solid var(--rule);
  background: var(--surface-2);
  border-radius: var(--radius) var(--radius) 0 0;
}

.order__id {
  color: var(--ink-2);
  font-size: 13px;
}

.order__total {
  margin-left: auto;
  color: var(--brand);
  font-size: 17px;
  font-weight: 600;
}

.lines {
  display: grid;
  margin: 0;
  padding: 0;
  list-style: none;
}

.line {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) auto;
  align-items: center;
  gap: 0.85rem;
  padding: 0.9rem 1.1rem;
  border-bottom: 1px solid var(--rule);
}

.line:last-child {
  border-bottom: none;
}

.line__body {
  min-width: 0;
}

.line__name {
  font-size: 13.5px;
}

.line__qty {
  margin-left: 0.35rem;
  color: var(--ink-3);
  font-size: 12.5px;
}

.line__meta {
  margin-top: 0.1rem;
  color: var(--ink-2);
  font-size: 12.5px;
}

.line__state {
  margin-top: 0.15rem;
  color: var(--ink-3);
  font-size: 12px;
}

.line__actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 0.4rem;
}

.line__actions button {
  height: 32px;
  font-size: 13px;
}
</style>

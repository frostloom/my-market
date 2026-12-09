<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError, yuan, type Order, type OrderLine } from '../shared/api'
import { listMyOrders, statusLabel } from './orders'
import { requestAfterSale } from './aftersale'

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
  /** Navigates to the review form for a line the buyer just received. */
  onReview?: (orderId: string, lineId: string) => void
}>()

const orders = ref<Order[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)

async function load() {
  error.value = ''
  busy.value = true
  try {
    orders.value = await listMyOrders(props.api)
  } catch (failure) {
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
    notice.value = `退款申请已提交（${request.status}）`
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

onMounted(load)
</script>

<template>
  <main class="orders">
    <h1>我的订单</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <p v-if="orders.length === 0 && !busy" data-test="no-orders">暂无订单</p>

    <section v-for="order in orders" :key="order.orderId" data-test="order">
      <h2>订单 {{ order.orderId }}</h2>
      <p data-test="status">{{ statusLabel(order.status) }}</p>
      <p data-test="payable">¥{{ yuan(order.payableCents) }}</p>

      <ul v-if="order.lines?.length">
        <li v-for="line in order.lines" :key="line.lineId" data-test="order-line">
          <span>SKU {{ line.skuId }} × {{ line.quantity }}</span>
          <span>¥{{ yuan(line.allocatedCents) }}</span>
          <button
            v-if="confirmable(line)"
            type="button"
            :data-test="`confirm-${line.lineId}`"
            :disabled="busy"
            @click="confirmReceipt(order, line)"
          >
            确认收货
          </button>
          <button
            v-if="reviewable(line)"
            type="button"
            :data-test="`review-${line.lineId}`"
            :disabled="busy"
            @click="props.onReview?.(order.orderId, line.lineId)"
          >
            评价
          </button>
          <button
            v-if="order.status === 'PAID' || order.status === 'FULFILLED'"
            type="button"
            :data-test="`refund-${line.lineId}`"
            :disabled="busy"
            @click="requestRefund(order, line.lineId)"
          >
            申请退款
          </button>
        </li>
      </ul>
    </section>
  </main>
</template>

<style scoped>
.orders {
  max-width: 48rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

li {
  display: flex;
  gap: 0.75rem;
  align-items: center;
  padding: 0.4rem 0;
}
</style>

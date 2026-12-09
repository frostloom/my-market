<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { MerchantApi, type ShopLine, type ShopOrder } from '../shared/api'
import { ApiError } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { describeFailure, money, timestamp } from '../shared/format'

/**
 * The shop's orders, and the hand-over.
 *
 * <p>A merchant reads only their own shop's lines and their own allocated share
 * — the server scopes both. The hand-over is the merchant saying a parcel went
 * out; the worker's carrier adapter refuses when no carrier is configured, so
 * without this the line waits forever. The waybill is required: a shipment
 * nobody can trace is not a shipment.
 *
 * <p>The ship command sends the version the row showed. A stale one loses, and
 * the page re-reads rather than retrying blind — another person may have
 * already handed the same parcel over.
 */
const props = defineProps<{ api: MerchantApi; shopId: number }>()

const STATUS_LABELS: Record<string, string> = {
  PENDING_PAYMENT: '待支付',
  PAID: '已支付',
  FULFILLED: '已完成',
  CANCELLED: '已取消',
}

const ORDER_TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING_PAYMENT: 'slate',
  PAID: 'amber',
  FULFILLED: 'pine',
  CANCELLED: 'slate',
}

/** The line's own fulfilment state, as the merchant reads it. */
const LINE_LABELS: Record<string, string> = {
  READY: '待发货',
  EXECUTING: '发货中',
  RESULT_UNKNOWN: '发货确认中',
  FAILED: '发货异常',
  SHIPPED: '已发货',
  DELIVERED: '买家已收货',
}

const orders = ref<ShopOrder[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const loaded = ref(false)
/** The line currently being shipped, so its waybill input is the one shown. */
const shipping = ref<number | null>(null)
const waybill = ref('')

const waiting = computed(() =>
  orders.value.flatMap((o) => o.lines).filter((l) => l.fulfilmentState === 'READY').length,
)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    orders.value = await props.api.listOrders(props.shopId)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    orders.value = []
    error.value = message(failure, '订单加载失败')
  } finally {
    busy.value = false
  }
}

function beginShip(line: ShopLine) {
  shipping.value = line.lineId
  waybill.value = ''
}

function cancelShip() {
  shipping.value = null
  waybill.value = ''
}

async function ship(order: ShopOrder, line: ShopLine) {
  error.value = ''
  notice.value = ''
  const ref = waybill.value.trim()
  if (ref === '') {
    error.value = '请填写运单号'
    return
  }
  busy.value = true
  try {
    await props.api.ship(props.shopId, order.orderId, line.lineId, ref, line.version)
    notice.value = `订单 ${order.orderId} 的商品已标记发货，运单 ${ref}`
    shipping.value = null
    waybill.value = ''
    await load()
  } catch (failure) {
    const text = message(failure, '发货失败')
    // The re-read clears the banner at its top, so the refusal is set after it.
    if (failure instanceof ApiError && (failure.status === 409 || failure.status === 404)) {
      await load()
    }
    error.value = text
  } finally {
    busy.value = false
  }
}

function shipable(line: ShopLine): boolean {
  return line.fulfilmentState === 'READY' || line.fulfilmentState === 'FAILED'
}

watch(() => props.shopId, load)
onMounted(load)
</script>

<template>
  <div class="shop-orders">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>订单</h1>
      <span v-if="loaded && waiting > 0" class="head__waiting">
        {{ waiting }} 件商品待发货
      </span>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <p v-if="loaded && orders.length === 0 && !busy" class="empty" data-test="no-orders">
      还没有订单
      <span class="empty__hint">买家下单后，属于本店的商品会出现在这里。</span>
    </p>

    <section v-for="order in orders" :key="order.orderId" class="order" data-test="order">
      <header class="order__head">
        <span class="order__id num">订单 {{ order.orderId }}</span>
        <StatusPill
          :label="STATUS_LABELS[order.status] ?? order.status"
          :tone="ORDER_TONES[order.status] ?? 'slate'"
        />
        <span class="order__time num">{{ timestamp(order.createdAt) }}</span>
      </header>

      <ul class="lines">
        <li v-for="line in order.lines" :key="line.lineId" class="line" data-test="order-line">
          <div class="line__body">
            <p class="line__name">{{ line.productName || `商品 ${line.productId}` }}</p>
            <p class="line__meta num">
              ¥{{ money(line.unitPriceCents) }} × {{ line.quantity }} · 本店分账 ¥{{ money(line.allocatedCents) }}
            </p>
          </div>
          <span class="line__state">
            {{ LINE_LABELS[line.fulfilmentState ?? ''] ?? line.fulfilmentState ?? '待支付' }}
          </span>

          <div v-if="shipping === line.lineId" class="ship">
            <input
              v-model="waybill"
              :data-test="`waybill-${line.lineId}`"
              placeholder="运单号"
              aria-label="运单号"
              @keyup.enter="ship(order, line)"
            />
            <button
              type="button"
              class="btn-primary"
              :data-test="`confirm-ship-${line.lineId}`"
              :disabled="busy"
              @click="ship(order, line)"
            >
              确认发货
            </button>
            <button type="button" class="btn-quiet" :disabled="busy" @click="cancelShip">取消</button>
          </div>
          <button
            v-else-if="shipable(line)"
            type="button"
            class="btn-primary"
            :data-test="`ship-${line.lineId}`"
            :disabled="busy"
            @click="beginShip(line)"
          >
            发货
          </button>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.shop-orders {
  max-width: 100%;
}

.head {
  display: flex;
  align-items: baseline;
  gap: 0.75rem;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.head__waiting {
  padding: 0.05em 0.6em;
  border-radius: 999px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 12px;
}

.head .btn-quiet {
  margin-left: auto;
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
  font-size: 13px;
}

.order__time {
  margin-left: auto;
  color: var(--ink-3);
  font-size: 12px;
}

.lines {
  display: grid;
  margin: 0;
  padding: 0;
  list-style: none;
}

.line {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto auto;
  align-items: center;
  gap: 0.85rem;
  padding: 0.85rem 1.1rem;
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

.line__meta {
  margin-top: 0.1rem;
  color: var(--ink-3);
  font-size: 12.5px;
}

.line__state {
  color: var(--ink-2);
  font-size: 12.5px;
  white-space: nowrap;
}

.ship {
  display: flex;
  align-items: center;
  gap: 0.4rem;
}

.ship input {
  width: 11rem;
  height: 32px;
}

.line > button,
.ship button {
  height: 32px;
  font-size: 13px;
}

@media (max-width: 720px) {
  .line {
    grid-template-columns: 1fr;
  }
}
</style>

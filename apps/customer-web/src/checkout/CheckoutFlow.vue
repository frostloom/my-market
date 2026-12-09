<script setup lang="ts">
import { onMounted, ref } from 'vue'
import type { ApiClient, Cart, Order } from '../shared/api'
import { ApiError, yuan } from '../shared/api'
import ProductArt from '../shared/ProductArt.vue'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'

/**
 * Cart → checkout → order, on one screen.
 *
 * <p>Every amount shown is the server's: the payable total comes from the cart
 * response, never from summing lines here. The checkout call carries the
 * operation id the page was given, so a double click is the same command
 * twice and the server returns one order.
 *
 * <p>The cart is loaded on arrival rather than behind a button. A cart screen
 * that opened empty and waited for "load" told the buyer their cart was empty
 * — the one thing a cart page must never get wrong. The failure case is a
 * message, not an empty cart.
 */
const props = defineProps<{
  api: ApiClient
  operationId: () => string
}>()

const emit = defineEmits<{ browse: [] }>()

const cart = ref<Cart | null>(null)
const order = ref<Order | null>(null)
const error = ref('')
const busy = ref(false)
/** Whether the cart read has answered. An unreachable cart is not an empty one. */
const loaded = ref(false)

async function loadCart() {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.getCart()
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '购物车加载失败'
  } finally {
    busy.value = false
  }
}

async function checkout() {
  if (!cart.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    const created = await props.api.checkout(cart.value.cartId, props.operationId())
    order.value = await props.api.getOrder(created.orderId)
    cart.value = await props.api.getCart()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '结算失败'
  } finally {
    busy.value = false
  }
}

const statusLabels: Record<Order['status'], string> = {
  PENDING_PAYMENT: '待支付',
  PAID: '已支付',
  FULFILLED: '已发货',
  CANCELLED: '已取消',
}

const TONES: Record<Order['status'], 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING_PAYMENT: 'seal',
  PAID: 'amber',
  FULFILLED: 'pine',
  CANCELLED: 'slate',
}

onMounted(loadCart)
</script>

<template>
  <div class="checkout-flow">
    <Feedback :error="error" />

    <section class="section" data-test="cart">
      <div class="section__head">
        <h2>购物车</h2>
        <button v-if="cart" type="button" class="btn-quiet" :disabled="busy" @click="loadCart">
          刷新
        </button>
      </div>

      <p v-if="!loaded && !busy && !error" class="empty">正在读取购物车…</p>

      <p v-else-if="loaded && cart && cart.lines.length === 0" class="empty" data-test="cart-empty">
        购物车是空的
        <span class="empty__hint">去商品页挑几件，再回来结算。</span>
      </p>

      <ul v-else-if="cart && cart.lines.length > 0" class="lines">
        <li v-for="line in cart.lines" :key="line.lineId" class="line" data-test="cart-line">
          <ProductArt :name="line.productName" :id="line.lineId" size="row" />
          <div class="line__body">
            <p class="line__name">{{ line.productName }}</p>
            <p class="line__unit num">¥{{ yuan(line.unitPriceCents) }} × {{ line.quantity }}</p>
          </div>
          <p class="line__sum num">¥{{ yuan(line.unitPriceCents * line.quantity) }}</p>
        </li>
      </ul>

      <div v-if="cart" class="totals">
        <p class="totals__row">
          <span>运费</span>
          <span class="num" data-test="shipping">¥{{ yuan(cart.shippingCents) }}</span>
        </p>
        <p class="totals__row totals__row--total">
          <span>应付</span>
          <span class="num totals__value" data-test="payable">¥{{ yuan(cart.payableCents) }}</span>
        </p>
        <div class="totals__actions">
          <button type="button" class="btn-quiet" @click="emit('browse')">继续挑选</button>
          <button
            type="button"
            class="btn-primary"
            data-test="checkout"
            :disabled="busy || !cart || cart.lines.length === 0"
            @click="checkout"
          >
            去支付
          </button>
        </div>
      </div>
    </section>

    <section v-if="order" class="section placed" data-test="order">
      <div class="section__head">
        <h2>订单已提交</h2>
        <span class="section__hint">订单号 {{ order.orderId }}</span>
      </div>
      <p class="placed__status">
        <StatusPill :label="statusLabels[order.status]" :tone="TONES[order.status]" />
        <span class="num placed__total">¥{{ yuan(order.payableCents) }}</span>
      </p>
      <p class="placed__note">
        在「订单」里可以查看物流、确认收货和申请退款。
      </p>
    </section>
  </div>
</template>

<style scoped>
.checkout-flow {
  max-width: 46rem;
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
  padding: 0.85rem 0;
  border-bottom: 1px solid var(--rule);
}

.line__body {
  min-width: 0;
}

.line__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 14px;
}

.line__unit {
  margin-top: 0.15rem;
  color: var(--ink-3);
  font-size: 12.5px;
}

.line__sum {
  color: var(--brand);
  font-size: 15px;
  font-weight: 600;
}

.totals {
  margin-top: 1rem;
  padding-top: 1rem;
  border-top: 1px solid var(--rule);
}

.totals__row {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  color: var(--ink-2);
  font-size: 13.5px;
}

.totals__row--total {
  margin-top: 0.4rem;
  color: var(--ink);
  font-size: 15px;
}

.totals__value {
  color: var(--brand);
  font-size: 24px;
  font-weight: 600;
}

.totals__actions {
  display: flex;
  justify-content: flex-end;
  gap: 0.6rem;
  margin-top: 1.1rem;
}

.placed__status {
  display: flex;
  align-items: baseline;
  gap: 0.75rem;
}

.placed__total {
  color: var(--brand);
  font-size: 20px;
  font-weight: 600;
}

.placed__note {
  margin-top: 0.6rem;
  color: var(--ink-3);
  font-size: 12.5px;
}
</style>

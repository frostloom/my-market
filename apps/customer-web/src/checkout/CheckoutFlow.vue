<script setup lang="ts">
import { ref } from 'vue'
import type { ApiClient, Cart, Order } from '../shared/api'
import { ApiError, yuan } from '../shared/api'

/**
 * Catalogue → cart → coupon-less checkout → order, in one thin screen.
 *
 * <p>Every amount shown is the server's: the payable total comes from the cart
 * response, never from summing lines here. The checkout call carries the
 * operation id the page was given, so a double click is the same command
 * twice and the server returns one order.
 */
const props = defineProps<{
  api: ApiClient
  operationId: () => string
}>()

const cart = ref<Cart | null>(null)
const order = ref<Order | null>(null)
const error = ref('')
const busy = ref(false)

async function loadCart() {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.getCart()
  } catch (failure) {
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
</script>

<template>
  <main class="checkout-flow">
    <h1>结算</h1>

    <button type="button" data-test="load-cart" :disabled="busy" @click="loadCart">
      加载购物车
    </button>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>

    <section v-if="cart" data-test="cart">
      <ul>
        <li v-for="line in cart.lines" :key="line.lineId">
          {{ line.productName }} × {{ line.quantity }} — ¥{{ yuan(line.unitPriceCents * line.quantity) }}
        </li>
      </ul>
      <p data-test="shipping">运费：¥{{ yuan(cart.shippingCents) }}</p>
      <p data-test="payable">应付：¥{{ yuan(cart.payableCents) }}</p>
      <button type="button" data-test="checkout" :disabled="busy" @click="checkout">
        去支付
      </button>
    </section>

    <section v-if="order" data-test="order">
      <h2>订单 {{ order.orderId }}</h2>
      <p>{{ statusLabels[order.status] }} — ¥{{ yuan(order.payableCents) }}</p>
      <p v-for="merchantOrderId in order.merchantOrderIds" :key="merchantOrderId">
        商家订单 {{ merchantOrderId }}
      </p>
    </section>
  </main>
</template>

<style scoped>
.checkout-flow {
  max-width: 40rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

button {
  padding: 0.5rem 1rem;
  margin-right: 0.5rem;
}
</style>

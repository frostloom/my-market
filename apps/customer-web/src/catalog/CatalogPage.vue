<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError, type Cart, type Product } from '../shared/api'
import { addToCart, listSellableProducts } from './catalog'
import { yuan } from '../shared/api'

/**
 * The catalogue, and the buyer's cart beside it.
 *
 * <p>Two things this page deliberately does not do. It does not keep a local
 * cart: every add returns the server's cart, and the total shown is that
 * response's `payableCents`, so the number the buyer reads is the one checkout
 * will charge. And it does not hide a failed add — the page says which product
 * failed and why, because a click that silently does nothing is worse than an
 * error.
 */
const props = defineProps<{ api: ApiClient }>()

const products = ref<Product[]>([])
const cart = ref<Cart | null>(null)
const error = ref('')
const busy = ref(false)

async function load() {
  error.value = ''
  busy.value = true
  try {
    products.value = await listSellableProducts(props.api)
    cart.value = await props.api.getCart()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '商品加载失败'
  } finally {
    busy.value = false
  }
}

async function add(product: Product) {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.addToCart(product.productId, 1)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '加入购物车失败'
  } finally {
    busy.value = false
  }
}

async function setQuantity(skuId: string, quantity: number) {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.setCartQuantity(skuId, quantity)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '修改数量失败'
  } finally {
    busy.value = false
  }
}

async function remove(skuId: string) {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.removeCartLine(skuId)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '删除失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="catalog">
    <h1>商品</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>

    <section data-test="products">
      <p v-if="products.length === 0 && !busy">暂无可售商品</p>
      <ul>
        <li v-for="product in products" :key="product.productId" data-test="product">
          <span data-test="product-name">{{ product.name }}</span>
          <span data-test="product-price">¥{{ yuan(product.priceCents) }}</span>
          <button
            type="button"
            :data-test="`add-${product.productId}`"
            :disabled="busy"
            @click="add(product)"
          >
            加入购物车
          </button>
        </li>
      </ul>
    </section>

    <section v-if="cart" data-test="cart">
      <h2>购物车</h2>
      <p v-if="cart.lines.length === 0" data-test="cart-empty">购物车是空的</p>
      <ul>
        <li v-for="line in cart.lines" :key="line.lineId" data-test="cart-line">
          {{ line.productName }}
          <button type="button" @click="setQuantity(line.lineId, line.quantity - 1)">−</button>
          <span data-test="line-quantity">{{ line.quantity }}</span>
          <button type="button" @click="setQuantity(line.lineId, line.quantity + 1)">+</button>
          <button type="button" :data-test="`remove-${line.lineId}`" @click="remove(line.lineId)">
            删除
          </button>
        </li>
      </ul>
      <p data-test="shipping">运费：¥{{ yuan(cart.shippingCents) }}</p>
      <p data-test="payable">应付：¥{{ yuan(cart.payableCents) }}</p>
    </section>
  </main>
</template>

<style scoped>
.catalog {
  max-width: 48rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}

button {
  padding: 0.25rem 0.6rem;
}
</style>

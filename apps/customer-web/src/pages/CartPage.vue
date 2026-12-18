<script setup lang="ts">
import { onMounted, ref } from 'vue'
import type { CartView } from '@my-market/web-api-client'
import { EmptyState, ErrorNotice, LoadingState, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const cart = ref<CartView | null>(null)
const loading = ref(true)
const error = ref<unknown>(null)
const busySku = ref<number | null>(null)

async function load() {
  loading.value = true
  error.value = null
  try {
    cart.value = await api.cart()
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function setQuantity(skuId: number, quantity: number) {
  busySku.value = skuId
  error.value = null
  try {
    cart.value = await api.updateCartLine(skuId, quantity)
  } catch (caught) {
    error.value = caught
  } finally {
    busySku.value = null
  }
}
async function remove(skuId: number) {
  busySku.value = skuId
  error.value = null
  try {
    cart.value = await api.removeCartLine(skuId)
  } catch (caught) {
    error.value = caught
  } finally {
    busySku.value = null
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">购物车</div><h1>我的购物车</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!cart?.lines.length" title="购物车还是空的" hint="去商城挑选商品，或让 AI 客服帮你加购。">
    <div class="row"><router-link class="btn" to="/">去逛商城</router-link></div>
  </EmptyState>
  <div v-else class="duo">
    <section class="panel">
      <div class="scroll">
        <table>
          <thead><tr><th>商品</th><th>单价</th><th>数量</th><th>小计</th><th></th></tr></thead>
          <tbody>
            <tr v-for="line in cart.lines" :key="line.lineId">
              <td>
                <div class="row">
                  <div class="thumb"></div>
                  <div><b>{{ line.productName }}</b><small>SKU {{ line.skuId }}</small></div>
                </div>
              </td>
              <td>{{ formatMoney(line.unitPriceCents) }}</td>
              <td>
                <div class="row">
                  <button class="btn ghost" :disabled="busySku === line.skuId || line.quantity <= 1" @click="setQuantity(line.skuId, line.quantity - 1)">-</button>
                  <span>{{ line.quantity }}</span>
                  <button class="btn ghost" :disabled="busySku === line.skuId" @click="setQuantity(line.skuId, line.quantity + 1)">+</button>
                </div>
              </td>
              <td>{{ formatMoney(line.unitPriceCents * line.quantity) }}</td>
              <td><button class="btn ghost" :disabled="busySku === line.skuId" @click="remove(line.skuId)">移除</button></td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <aside class="panel" style="margin:0">
      <div class="cap">订单汇总</div>
      <div class="row between"><span>商品金额</span><b>{{ formatMoney(cart.payableCents - cart.shippingCents) }}</b></div>
      <div class="row between mt"><span>运费</span><b>{{ formatMoney(cart.shippingCents) }}</b></div>
      <hr />
      <div class="row between"><span>应付合计</span><b class="num">{{ formatMoney(cart.payableCents) }}</b></div>
      <router-link class="btn mt" style="width:100%" to="/checkout">去结算</router-link>
    </aside>
  </div>
</template>

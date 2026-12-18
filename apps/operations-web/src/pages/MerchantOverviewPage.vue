<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { ErrorNotice, LoadingState, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'

const overview = ref<Record<string, any> | null>(null)
const loading = ref(false)
const error = ref<unknown>(null)

async function load() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    overview.value = (await api.shopOverview(selectedShopId.value)) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
watch(selectedShopId, load)
onMounted(async () => {
  await loadShops(true)
  await load()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">商家中心</div><h1>经营概览</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }}</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <div v-else-if="overview" class="grid" style="--n: 3">
    <section class="panel">
      <div class="cap">已支付订单</div>
      <div class="num">{{ overview.paidOrderCount }}</div>
    </section>
    <section class="panel">
      <div class="cap">已支付销售额</div>
      <div class="num">{{ formatMoney(Number(overview.paidSalesCents)) }}</div>
    </section>
    <section class="panel">
      <div class="cap">待发货任务</div>
      <div class="num">{{ overview.pendingShipmentCount }}</div>
    </section>
    <section class="panel">
      <div class="cap">待处理售后</div>
      <div class="num">{{ overview.pendingAfterSaleDecisionCount }}</div>
    </section>
    <section class="panel">
      <div class="cap">退款处理中</div>
      <div class="num">{{ overview.refundingAfterSaleCount }}</div>
    </section>
  </div>
  <section v-else class="panel">
    <p class="muted">选择店铺后展示经营概览。</p>
  </section>
</template>

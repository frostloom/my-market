<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const orders = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)

onMounted(async () => {
  try {
    orders.value = (await api.orders()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">订单</div><h1>我的订单</h1></div>
    <router-link class="btn ghost" to="/">继续逛逛</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!orders.length" title="还没有订单" hint="从购物车结算后，订单会出现在这里。">
    <div class="row"><router-link class="btn" to="/">去逛商城</router-link></div>
  </EmptyState>
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>订单号</th><th>金额</th><th>状态</th><th>下单时间</th><th></th></tr></thead>
        <tbody>
          <tr v-for="order in orders" :key="order.orderId">
            <td>#{{ order.orderId }}</td>
            <td>{{ formatMoney(Number(order.payableCents)) }}</td>
            <td><StatusBadge :status="order.status" /></td>
            <td>{{ formatDate(order.createdAt) }}</td>
            <td><router-link class="btn ghost" :to="`/orders/${order.orderId}`">查看详情</router-link></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

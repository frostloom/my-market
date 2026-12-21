<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const items = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)

onMounted(async () => {
  try {
    const result = (await api.afterSales()) as unknown as Array<Record<string, any>> | { items?: Array<Record<string, any>> }
    items.value = Array.isArray(result) ? result : result.items ?? []
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">售后</div><h1>我的售后</h1></div>
    <router-link class="btn ghost" to="/orders">查看订单</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="没有售后申请" hint="在订单详情中可对已支付订单行申请售后。" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>申请号</th><th>商品</th><th>数量</th><th>退款金额</th><th>原因</th><th>状态</th><th>创建时间</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in items" :key="item.requestId">
            <td>#{{ item.requestId }}</td>
            <td>{{ item.productName }}</td>
            <td>{{ item.quantity }}</td>
            <td>{{ formatMoney(Number(item.refundCents)) }}</td>
            <td>{{ item.reason }}</td>
            <td><StatusBadge :status="item.status" /></td>
            <td>{{ formatDate(item.createdAt) }}</td>
            <td><router-link class="btn ghost" :to="`/after-sales/${item.requestId}`">查看详情</router-link></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

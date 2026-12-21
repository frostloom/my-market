<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const items = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')

async function load() {
  loading.value = true
  error.value = null
  try {
    items.value = (await api.afterSaleQueue()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function refund(item: Record<string, any>) {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.refundAfterSale(Number(item.requestId), Number(item.generation))
    message.value = `售后 #${item.requestId} 已执行退款`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>售后仲裁与退款</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="没有待处理售后" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>申请</th><th>店铺</th><th>买家</th><th>商品</th><th>退款</th><th>原因</th><th>凭证</th><th>状态</th><th>创建</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="item in items" :key="item.requestId">
            <td>#{{ item.requestId }}</td>
            <td>{{ item.shopId }}</td>
            <td>{{ item.subjectId }}</td>
            <td>{{ item.productName }} ×{{ item.quantity }}</td>
            <td>{{ formatMoney(Number(item.refundCents)) }}</td>
            <td>{{ item.reason }}</td>
            <td>
              <div v-if="item.evidenceRefs?.length" class="media-strip">
                <img v-for="url in item.evidenceRefs" :key="url" :src="url" alt="售后凭证" />
              </div>
              <span v-else>-</span>
            </td>
            <td><StatusBadge :status="item.status" /></td>
            <td>{{ formatDate(item.createdAt) }}</td>
            <td><button class="btn ghost" :disabled="busy || item.status !== 'REFUNDING'" @click="refund(item)">执行退款</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

<style scoped>
.media-strip {
  display: flex;
  gap: 6px;
}
.media-strip img {
  width: 48px;
  height: 48px;
  object-fit: cover;
  border-radius: 6px;
}
</style>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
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
    items.value = (await api.fulfillmentQueue()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function retry(item: Record<string, any>) {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.retryFulfillment(Number(item.taskId), Number(item.version))
    message.value = `履约任务 #${item.taskId} 已重试`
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
    <div><div class="cap">平台运营</div><h1>履约队列</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="履约队列为空" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>任务</th><th>订单/行</th><th>类型</th><th>数量</th><th>状态</th><th>尝试</th><th>下次运行</th><th>错误</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="item in items" :key="item.taskId">
            <td>#{{ item.taskId }}</td>
            <td>#{{ item.orderId }} / #{{ item.lineId }}</td>
            <td>{{ item.kind }}</td>
            <td>{{ item.quantity }}</td>
            <td><StatusBadge :status="item.state" /></td>
            <td>{{ item.attempts }}</td>
            <td>{{ formatDate(item.nextRunAt) }}</td>
            <td>{{ item.lastError || '-' }}</td>
            <td><button class="btn ghost" :disabled="busy || !item.retryable" @click="retry(item)">重试</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

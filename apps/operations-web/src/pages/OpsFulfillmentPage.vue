<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
import { api } from '../api'

const items = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const detail = ref<Record<string, any> | null>(null)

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
async function inspect(item: Record<string, any>) {
  error.value = null
  try {
    detail.value = (await api.fulfillmentTask(Number(item.taskId))) as Record<string, any>
  } catch (caught) {
    error.value = caught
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
            <td>
              <div class="row">
                <button class="btn ghost" type="button" @click="inspect(item)">详情</button>
                <button class="btn ghost" :disabled="busy || !item.retryable" @click="retry(item)">重试</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
  <section v-if="detail" class="panel">
    <div class="row between">
      <h3>履约任务 #{{ detail.taskId }}</h3>
      <StatusBadge :status="detail.state" />
    </div>
    <div class="grid mt" style="--n: 3">
      <div><small class="muted">订单 / 行</small><div>#{{ detail.orderId }} / #{{ detail.lineId }}</div></div>
      <div><small class="muted">类型 / 数量</small><div>{{ detail.kind }} × {{ detail.quantity }}</div></div>
      <div><small class="muted">金额</small><div>{{ detail.amountCents }} 分</div></div>
      <div><small class="muted">尝试次数</small><div>{{ detail.attempts }}</div></div>
      <div><small class="muted">租约持有者</small><div>{{ detail.leaseOwner || '-' }}</div></div>
      <div><small class="muted">租约到期</small><div>{{ formatDate(detail.leaseUntil) }}</div></div>
      <div><small class="muted">发货引用</small><div>{{ detail.shipmentRef || '-' }}</div></div>
      <div><small class="muted">下次运行</small><div>{{ formatDate(detail.nextRunAt) }}</div></div>
      <div><small class="muted">最近错误</small><div>{{ detail.lastError || '-' }}</div></div>
    </div>
  </section>
</template>

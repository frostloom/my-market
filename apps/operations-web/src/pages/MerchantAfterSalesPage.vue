<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'

const items = ref<Array<Record<string, any>>>([])
const loading = ref(false)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')

async function load() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    items.value = (await api.shopAfterSales(Number(selectedShopId.value))) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function decide(item: Record<string, any>, decision: 'APPROVE' | 'REJECT') {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.decideAfterSale(Number(item.requestId), {
      decision,
      expectedVersion: Number(item.version),
      shopId: Number(selectedShopId.value),
    })
    message.value = `已${decision === 'APPROVE' ? '同意' : '拒绝'}售后 #${item.requestId}`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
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
    <div><div class="cap">商家中心</div><h1>售后处理</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }}</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="暂无售后申请" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>申请</th><th>商品</th><th>数量</th><th>退款</th><th>原因</th><th>凭证</th><th>状态</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="item in items" :key="item.requestId">
            <td>#{{ item.requestId }}</td>
            <td>{{ item.productName }}</td>
            <td>{{ item.quantity }}</td>
            <td>{{ formatMoney(Number(item.refundCents)) }}</td>
            <td>{{ item.reason }}</td>
            <td>
              <div v-if="item.evidenceRefs?.length" class="media-strip">
                <img v-for="url in item.evidenceRefs" :key="url" :src="url" alt="售后凭证" />
              </div>
              <span v-else>-</span>
            </td>
            <td><StatusBadge :status="item.status" /></td>
            <td>
              <div v-if="item.status === 'REQUESTED'" class="row">
                <button class="btn ghost" :disabled="busy" @click="decide(item, 'APPROVE')">同意</button>
                <button class="btn ghost" :disabled="busy" @click="decide(item, 'REJECT')">拒绝</button>
              </div>
              <span v-else class="muted">-</span>
            </td>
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

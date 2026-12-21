<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'

const orders = ref<Array<Record<string, any>>>([])
const loading = ref(false)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const tracking = ref<Record<number, string>>({})
const detail = ref<Record<string, any> | null>(null)

async function inspect(order: Record<string, any>) {
  if (!selectedShopId.value) return
  error.value = null
  try {
    detail.value = (await api.shopOrder(Number(selectedShopId.value), Number(order.orderId))) as Record<string, any>
  } catch (caught) {
    error.value = caught
  }
}

async function load() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    orders.value = (await api.shopOrders(selectedShopId.value)) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function ship(order: Record<string, any>, line: Record<string, any>) {
  if (!selectedShopId.value) return
  const refValue = (tracking.value[Number(line.lineId)] ?? '').trim()
  if (!refValue) {
    error.value = new Error('请填写物流单号')
    return
  }
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.shipLine(Number(selectedShopId.value), Number(order.orderId), Number(line.lineId), {
      trackingRef: refValue,
      expectedVersion: Number(line.version),
    })
    message.value = `订单 #${order.orderId} 行 #${line.lineId} 已发货`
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
    <div><div class="cap">商家中心</div><h1>订单与发货</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }}</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!orders.length" title="暂无店铺订单" hint="买家下单后，店铺订单会出现在这里。" />
  <div v-else class="stack">
    <section v-for="order in orders" :key="order.orderId" class="panel">
      <div class="row between">
        <div><b>订单 #{{ order.orderId }}</b><small>{{ formatDate(order.createdAt) }}</small></div>
        <div class="row">
          <button class="btn ghost" type="button" @click="inspect(order)">查看详情</button>
          <StatusBadge :status="order.status" />
        </div>
      </div>
      <div class="scroll mt">
        <table>
          <thead><tr><th>行</th><th>商品</th><th>数量</th><th>分摊</th><th>履约状态</th><th>发货</th></tr></thead>
          <tbody>
            <tr v-for="line in order.lines" :key="line.lineId">
              <td>#{{ line.lineId }}</td>
              <td>{{ line.productName || line.productId }}</td>
              <td>{{ line.quantity }}</td>
              <td>{{ formatMoney(Number(line.allocatedCents)) }}</td>
              <td><StatusBadge :status="line.fulfilmentState" /></td>
              <td>
                <div v-if="line.fulfilmentState === 'READY' || line.fulfilmentState === 'FAILED' || line.fulfilmentState === 'RESULT_UNKNOWN'" class="row">
                  <input v-model="tracking[Number(line.lineId)]" placeholder="物流单号" />
                  <button class="btn ghost" :disabled="busy" @click="ship(order, line)">发货</button>
                </div>
                <span v-else class="muted">-</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <section v-if="detail" class="panel">
      <div class="row between">
        <h3>订单详情 #{{ detail.orderId }}</h3>
        <StatusBadge :status="detail.status" />
      </div>
      <p class="muted">店铺 #{{ detail.shopId }} · 下单时间 {{ formatDate(detail.createdAt) }} · {{ (detail.lines ?? []).length }} 个订单行</p>
      <div class="scroll mt">
        <table>
          <thead><tr><th>行</th><th>商品</th><th>数量</th><th>单价</th><th>分摊</th><th>履约状态</th><th>版本</th></tr></thead>
          <tbody>
            <tr v-for="line in detail.lines" :key="line.lineId">
              <td>#{{ line.lineId }}</td>
              <td>{{ line.productName || `#${line.productId}` }}</td>
              <td>{{ line.quantity }}</td>
              <td>{{ formatMoney(Number(line.unitPriceCents)) }}</td>
              <td>{{ formatMoney(Number(line.allocatedCents)) }}</td>
              <td><StatusBadge :status="line.fulfilmentState" /></td>
              <td>{{ line.version }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

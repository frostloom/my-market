<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, formatDate } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'
import { operationId } from '../ids'

const stock = ref<Array<Record<string, any>>>([])
const movements = ref<Array<Record<string, any>>>([])
const selectedSkuId = ref<number | null>(null)
const quantity = ref(10)
const reason = ref('商家补货')
const loading = ref(false)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')

async function load() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    stock.value = (await api.shopInventory(selectedShopId.value)) as Array<Record<string, any>>
    if (selectedSkuId.value && !stock.value.some((row) => Number(row.skuId) === selectedSkuId.value)) {
      selectedSkuId.value = null
      movements.value = []
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function selectSku(skuId: number) {
  if (!selectedShopId.value) return
  selectedSkuId.value = skuId
  error.value = null
  try {
    movements.value = (await api.inventoryMovements(selectedShopId.value, skuId)) as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  }
}
async function stockIn() {
  if (!selectedShopId.value || !selectedSkuId.value) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.stockIn(selectedShopId.value, selectedSkuId.value, {
      quantity: Number(quantity.value),
      reason: reason.value.trim(),
      idemKey: operationId('stock'),
    })
    message.value = '库存已入账'
    await load()
    await selectSku(selectedSkuId.value)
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
    <div><div class="cap">商家中心</div><h1>库存与流水</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }}</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="selectedShopId && !stock.length" title="暂无库存记录" hint="商品上架并入库后会显示库存。" />
  <section v-if="stock.length" class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>SKU / 商品</th><th>状态</th><th>可售</th><th>秒杀占用</th><th>订单预占</th><th>已售</th><th>退回</th><th>总量</th><th></th></tr></thead>
        <tbody>
          <tr v-for="row in stock" :key="row.skuId">
            <td>#{{ row.skuId }} {{ row.name }}</td>
            <td>{{ row.status }}</td>
            <td>{{ row.ordinaryAvailable }}</td>
            <td>{{ row.seckillAllocated }}</td>
            <td>{{ row.orderReserved }}</td>
            <td>{{ row.sold }}</td>
            <td>{{ row.returned }}</td>
            <td>{{ row.traceableTotal }}</td>
            <td><button class="btn ghost" type="button" @click="selectSku(Number(row.skuId))">选择</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
  <section v-if="selectedSkuId" class="panel">
    <h3>SKU #{{ selectedSkuId }} 入库与流水</h3>
    <div class="field-row mt">
      <label class="field"><span>入库数量</span><input v-model.number="quantity" type="number" min="1" /></label>
      <label class="field"><span>备注</span><input v-model="reason" /></label>
      <button class="btn" type="button" :disabled="busy || quantity <= 0" @click="stockIn">确认入库</button>
    </div>
    <EmptyState v-if="!movements.length" title="暂无入库流水" />
    <table v-else class="table mt">
      <thead><tr><th>时间</th><th>类型</th><th>数量</th><th>幂等键</th><th>关联</th></tr></thead>
      <tbody>
        <tr v-for="movement in movements" :key="movement.id">
          <td>{{ formatDate(movement.occurredAt) }}</td>
          <td>{{ movement.kind }}</td>
          <td>{{ movement.quantity }}</td>
          <td><small>{{ movement.idemKey }}</small></td>
          <td>{{ movement.referenceId ?? '-' }}</td>
        </tr>
      </tbody>
    </table>
  </section>
</template>

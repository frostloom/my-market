<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'

const products = ref<Array<Record<string, any>>>([])
const loading = ref(false)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const name = ref('')
const spec = ref('')
const priceCents = ref(1000)
const aiProduct = ref(false)
const entitlementKind = ref('NONE')
const entitlementPlanRef = ref('')
const priceEdits = ref<Record<number, number>>({})

async function load() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    products.value = (await api.products(selectedShopId.value)) as unknown as Array<Record<string, any>>
    priceEdits.value = Object.fromEntries(products.value.map((product) => [product.productId, product.priceCents]))
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function create() {
  if (!selectedShopId.value || !name.value.trim()) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.createProduct({
      shopId: selectedShopId.value,
      name: name.value.trim(),
      spec: spec.value.trim(),
      priceCents: Number(priceCents.value),
      aiProduct: aiProduct.value,
      entitlementPlanRef: entitlementPlanRef.value.trim() || undefined,
      entitlementKind: entitlementKind.value,
    })
    name.value = ''
    spec.value = ''
    message.value = '草稿已创建'
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function submit(product: Record<string, any>) {
  busy.value = true
  error.value = null
  try {
    await api.submitProduct(Number(product.productId), Number(product.version))
    message.value = '已提交审核'
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function publishPrice(product: Record<string, any>) {
  busy.value = true
  error.value = null
  try {
    await api.publishPrice({
      skuId: Number(product.productId),
      priceCents: Number(priceEdits.value[Number(product.productId)]),
      expectedVersion: Number(product.priceVersion),
    })
    message.value = '价格已更新'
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
    <div><div class="cap">商家中心</div><h1>商品与价格</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }}</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section v-if="selectedShopId" class="panel">
    <h3>新建商品草稿</h3>
    <div class="field-row mt">
      <label class="field"><span>名称</span><input v-model="name" /></label>
      <label class="field"><span>规格</span><input v-model="spec" /></label>
      <label class="field"><span>价格（分）</span><input v-model.number="priceCents" type="number" min="0" /></label>
      <label class="field"><span>权益类型</span>
        <select v-model="entitlementKind"><option value="NONE">NONE</option><option value="CREDIT">CREDIT</option><option value="SUBSCRIPTION">SUBSCRIPTION</option></select>
      </label>
      <label class="field"><span>套餐引用</span><input v-model="entitlementPlanRef" /></label>
      <label class="row"><input v-model="aiProduct" type="checkbox" /><span>AI 商品</span></label>
      <button class="btn" :disabled="busy || !name.trim()" @click="create">创建草稿</button>
    </div>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!products.length" title="暂无商品" hint="选择店铺后会显示商品列表。" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>ID</th><th>名称</th><th>规格</th><th>现价</th><th>状态</th><th>版本</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="product in products" :key="product.productId">
            <td>#{{ product.productId }}</td>
            <td>{{ product.name }}</td>
            <td>{{ product.spec }}</td>
            <td>{{ formatMoney(Number(product.priceCents)) }}</td>
            <td><StatusBadge :status="product.status" /></td>
            <td>{{ product.version }}</td>
            <td>
              <div class="row">
                <button v-if="product.status === 'DRAFT'" class="btn ghost" :disabled="busy" @click="submit(product)">提交审核</button>
                <input v-model.number="priceEdits[Number(product.productId)]" type="number" min="0" style="width:110px" />
                <button class="btn ghost" :disabled="busy" @click="publishPrice(product)">更新价格</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

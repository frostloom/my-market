<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const queue = ref<Array<Record<string, any>>>([])
const loading = ref(false)
const operations = ref<{
  categories: Array<Record<string, any>>
  products: Array<Record<string, any>>
  total: number
}>({ categories: [], products: [], total: 0 })
const opsLoading = ref(false)
const opsError = ref<unknown>(null)
const filterCategory = ref('')
const filterStatus = ref('')
const filterQ = ref('')
const productId = ref<number | null>(null)
const expectedVersion = ref(0)
const decision = ref<'APPROVE' | 'REJECT'>('APPROVE')
const busy = ref(false)
const error = ref<unknown>(null)
const result = ref<Record<string, any> | null>(null)
const message = ref('')
const draftVariants = ref<Array<{ name: string; spec: string; priceCents: number }>>([])
const draft = ref({
  shopId: 1,
  name: '',
  spec: '',
  category: '精选',
  priceCents: 1000,
  aiProduct: false,
  entitlementKind: 'NONE',
  entitlementPlanRef: '',
})

async function loadQueue() {
  loading.value = true
  error.value = null
  try {
    queue.value = (await api.pendingProducts()) as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function loadOperations() {
  opsLoading.value = true
  opsError.value = null
  try {
    operations.value = (await api.productOperations({
      category: filterCategory.value || undefined,
      status: filterStatus.value || undefined,
      q: filterQ.value.trim() || undefined,
    })) as {
      categories: Array<Record<string, any>>
      products: Array<Record<string, any>>
      total: number
    }
  } catch (caught) {
    opsError.value = caught
  } finally {
    opsLoading.value = false
  }
}
function selectCategory(category: string) {
  filterCategory.value = category
  void loadOperations()
}
function select(product: Record<string, any>) {
  productId.value = Number(product.productId)
  expectedVersion.value = Number(product.version)
  result.value = null
}
async function createOnBehalf() {
  if (!draft.value.name.trim()) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const created = (await api.createProduct({
      shopId: Number(draft.value.shopId),
      name: draft.value.name.trim(),
      spec: draft.value.spec.trim(),
      category: draft.value.category.trim() || undefined,
      priceCents: Number(draft.value.priceCents),
      aiProduct: draft.value.aiProduct,
      entitlementKind: draft.value.entitlementKind,
      entitlementPlanRef: draft.value.entitlementPlanRef.trim() || undefined,
      variants: draftVariants.value
        .filter((variant) => variant.name.trim())
        .map((variant) => ({
          name: variant.name.trim(),
          spec: variant.spec.trim(),
          priceCents: Number(variant.priceCents),
        })),
    })) as Record<string, any>
    message.value = `已代建草稿 #${created.productId}（版本 ${created.version}）`
    draft.value.name = ''
    draft.value.spec = ''
    draftVariants.value = []
    await loadOperations()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function review() {
  if (!productId.value) return
  busy.value = true
  error.value = null
  result.value = null
  try {
    result.value = (await api.reviewProduct(Number(productId.value), {
      decision: decision.value,
      expectedVersion: Number(expectedVersion.value),
    })) as Record<string, any>
    await loadQueue()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
onMounted(() => {
  void loadOperations()
  void loadQueue()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>商品与品类运营</h1></div>
    <div class="row">
      <button class="btn ghost" type="button" :disabled="opsLoading" @click="loadOperations">刷新品类视图</button>
      <button class="btn ghost" type="button" :disabled="loading" @click="loadQueue">刷新队列</button>
    </div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <div class="row between">
      <h2>多品类运营视图</h2>
      <small class="muted">共 {{ operations.total }} 件商品</small>
    </div>
    <ErrorNotice :error="opsError" />
    <div class="row mt">
      <button
        class="btn ghost"
        :class="{ on: !filterCategory }"
        type="button"
        @click="selectCategory('')"
      >全部品类</button>
      <button
        v-for="item in operations.categories"
        :key="String(item.category)"
        class="btn ghost"
        :class="{ on: filterCategory === String(item.category) }"
        type="button"
        @click="selectCategory(String(item.category))"
      >
        {{ item.category }} · {{ item.total }}
        <small class="muted">已上架 {{ item.published }} / 待审 {{ item.pendingReview }} / 草稿 {{ item.draft }}</small>
      </button>
    </div>
    <form class="filters mt" @submit.prevent="loadOperations">
      <input v-model="filterQ" class="input" placeholder="搜索商品、店铺 ID 或品类" />
      <select v-model="filterStatus" aria-label="商品状态" @change="loadOperations">
        <option value="">全部状态</option>
        <option value="DRAFT">草稿</option>
        <option value="PENDING_REVIEW">待审核</option>
        <option value="PUBLISHED">已上架</option>
        <option value="DELISTED">已退回</option>
      </select>
      <button class="btn" type="submit">筛选</button>
    </form>
    <LoadingState v-if="opsLoading" />
    <EmptyState v-else-if="!operations.products.length" title="没有符合条件的商品" hint="调整品类、状态或关键词后再试。" />
    <table v-else class="table mt">
      <thead>
        <tr><th>商品</th><th>SKU 选项</th><th>品类</th><th>店铺</th><th>价格</th><th>版本</th><th>状态</th></tr>
      </thead>
      <tbody>
        <tr v-for="product in operations.products" :key="String(product.productId)">
          <td>#{{ product.productId }} {{ product.name }}<br /><small class="muted">{{ product.spec }}</small></td>
          <td>
            <span v-if="product.variants?.length">{{ product.variants.map((variant: any) => variant.name).join(' / ') }}</span>
            <span v-else class="muted">默认规格</span>
          </td>
          <td>{{ product.category || '精选' }}</td>
          <td>{{ product.shopId }}</td>
          <td>{{ formatMoney(Number(product.priceCents)) }}</td>
          <td>{{ product.version }}</td>
          <td><StatusBadge :status="product.status" /></td>
        </tr>
      </tbody>
    </table>
  </section>
  <section class="panel">
    <div class="row between">
      <h2>待审核商品</h2>
      <small class="muted">{{ queue.length }} 件</small>
    </div>
    <LoadingState v-if="loading" />
    <EmptyState v-else-if="!queue.length" title="暂无待审核商品" hint="商家提交商品后会出现在这里。" />
    <table v-else class="table mt">
      <thead>
        <tr><th>商品</th><th>SKU 选项</th><th>品类</th><th>店铺</th><th>价格</th><th>版本</th><th>状态</th><th>操作</th></tr>
      </thead>
      <tbody>
        <tr v-for="product in queue" :key="product.productId">
          <td>#{{ product.productId }} {{ product.name }}<br /><small class="muted">{{ product.spec }}</small></td>
          <td>
            <span v-if="product.variants?.length">{{ product.variants.map((variant: any) => variant.name).join(' / ') }}</span>
            <span v-else class="muted">默认规格</span>
          </td>
          <td>{{ product.category || '精选' }}</td>
          <td>{{ product.shopId }}</td>
          <td>{{ formatMoney(product.priceCents) }}</td>
          <td>{{ product.version }}</td>
          <td><StatusBadge :status="product.status" /></td>
          <td><button class="btn ghost" type="button" @click="select(product)">选择审核</button></td>
        </tr>
      </tbody>
    </table>
  </section>
  <section class="panel">
    <h2>运营代建商品草稿</h2>
    <p class="muted">为指定店铺创建草稿，草稿进入商家商品列表后可继续提交审核。</p>
    <div class="field-row mt">
      <label class="field"><span>店铺 ID</span><input v-model.number="draft.shopId" type="number" min="1" /></label>
      <label class="field"><span>名称</span><input v-model="draft.name" /></label>
      <label class="field"><span>规格</span><input v-model="draft.spec" /></label>
      <label class="field"><span>品类</span><input v-model="draft.category" placeholder="精选" /></label>
      <label class="field"><span>价格（分）</span><input v-model.number="draft.priceCents" type="number" min="0" /></label>
      <label class="field"><span>权益类型</span>
        <select v-model="draft.entitlementKind">
          <option value="NONE">NONE</option>
          <option value="CREDIT">CREDIT</option>
          <option value="SUBSCRIPTION">SUBSCRIPTION</option>
        </select>
      </label>
      <label class="field"><span>套餐引用</span><input v-model="draft.entitlementPlanRef" /></label>
      <label class="row"><input v-model="draft.aiProduct" type="checkbox" /> <span>AI 商品</span></label>
      <button class="btn" type="button" :disabled="busy || !draft.name.trim() || draft.shopId < 1" @click="createOnBehalf">代建草稿</button>
      <button class="btn ghost" type="button" @click="draftVariants.push({ name: '', spec: '', priceCents: Number(draft.priceCents) || 0 })">添加规格选项</button>
    </div>
    <div v-if="draftVariants.length" class="mt">
      <div v-for="(variant, index) in draftVariants" :key="index" class="row mt">
        <input v-model="variant.name" placeholder="规格名称" />
        <input v-model="variant.spec" placeholder="规格描述" />
        <input v-model.number="variant.priceCents" type="number" min="0" placeholder="价格（分）" />
        <button class="btn ghost" type="button" @click="draftVariants.splice(index, 1)">删除</button>
      </div>
    </div>
  </section>
  <section class="panel">
    <h2>审核决定</h2>
    <p v-if="!productId" class="muted mt">从队列选择商品，或填写商品 ID 与当前版本。</p>
    <div class="field-row mt">
      <label class="field"><span>商品 ID</span><input v-model.number="productId" type="number" min="1" /></label>
      <label class="field"><span>期望版本</span><input v-model.number="expectedVersion" type="number" min="0" /></label>
      <label class="field"><span>决定</span>
        <select v-model="decision"><option value="APPROVE">通过</option><option value="REJECT">退回</option></select>
      </label>
      <button class="btn" :disabled="busy || !productId" @click="review">提交审核</button>
    </div>
    <div v-if="result" class="note mt">
      商品 #{{ result.productId }} {{ result.name }} → {{ result.status }}（版本 {{ result.version }}）
    </div>
  </section>
</template>

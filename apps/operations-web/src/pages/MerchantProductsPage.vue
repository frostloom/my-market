<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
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
const category = ref('精选')
const priceCents = ref(1000)
const aiProduct = ref(false)
const entitlementKind = ref('NONE')
const entitlementPlanRef = ref('')
const priceEdits = ref<Record<number, number>>({})
const variantDrafts = ref<Array<{ name: string; spec: string; priceCents: number }>>([])
const variantTarget = ref<number | null>(null)
const newVariant = ref({ name: '', spec: '', priceCents: 0 })
function addVariantDraft() {
  variantDrafts.value.push({ name: '', spec: '', priceCents: Number(priceCents.value) || 0 })
}
function openVariantPanel(productId: number, basePrice: number) {
  variantTarget.value = variantTarget.value === productId ? null : productId
  newVariant.value = { name: '', spec: '', priceCents: Number(basePrice) || 0 }
}
async function addVariant(productId: number) {
  if (!newVariant.value.name.trim()) return
  busy.value = true
  error.value = null
  try {
    await api.addProductVariant(productId, {
      name: newVariant.value.name.trim(),
      spec: newVariant.value.spec.trim(),
      priceCents: Number(newVariant.value.priceCents),
    })
    message.value = `已为商品 #${productId} 添加规格`
    newVariant.value = { name: '', spec: '', priceCents: 0 }
    variantTarget.value = null
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
const editingId = ref<number | null>(null)
const editForm = ref({
  name: '',
  spec: '',
  category: '精选',
  aiProduct: false,
  entitlementKind: 'NONE',
  entitlementPlanRef: '',
  priceCents: 0,
  priceVersion: 0,
  images: [] as string[],
  attributes: [] as Array<{ key: string; value: string }>,
})
const editPreview = computed(() => ({
  name: editForm.value.name || '商品名称',
  spec: editForm.value.spec || '规格待填写',
  category: editForm.value.category.trim() || '精选',
  priceCents: Number(editForm.value.priceCents) || 0,
  images: editForm.value.images,
  attributes: Object.fromEntries(editForm.value.attributes
    .filter((entry) => entry.key.trim())
    .map((entry) => [entry.key.trim(), entry.value])),
}))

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
      category: category.value.trim() || undefined,
      priceCents: Number(priceCents.value),
      aiProduct: aiProduct.value,
      entitlementPlanRef: entitlementPlanRef.value.trim() || undefined,
      entitlementKind: entitlementKind.value,
      variants: variantDrafts.value
        .filter((variant) => variant.name.trim())
        .map((variant) => ({
          name: variant.name.trim(),
          spec: variant.spec.trim(),
          priceCents: Number(variant.priceCents),
        })),
    })
    name.value = ''
    spec.value = ''
    variantDrafts.value = []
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
function openEdit(product: Record<string, any>) {
  editingId.value = Number(product.productId)
  editForm.value = {
    name: String(product.name ?? ''),
    spec: String(product.spec ?? ''),
    category: String(product.category ?? '精选'),
    aiProduct: Boolean(product.aiProduct),
    entitlementKind: String(product.entitlementKind ?? 'NONE'),
    entitlementPlanRef: String(product.entitlementPlanRef ?? ''),
    priceCents: Number(product.priceCents ?? 0),
    priceVersion: Number(product.priceVersion ?? 0),
    images: [...(product.images ?? [])],
    attributes: Object.entries(product.attributes ?? {}).map(([key, value]) => ({ key, value: String(value) })),
  }
  error.value = null
  message.value = ''
}
function closeEdit() {
  editingId.value = null
}
async function uploadProductImage(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  busy.value = true
  error.value = null
  try {
    const uploaded = await api.uploadMedia(file)
    if (editForm.value.images.length >= 8) {
      throw new Error('最多上传 8 张商品图片')
    }
    editForm.value.images.push(uploaded.url)
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
    input.value = ''
  }
}
async function saveEdit() {
  if (!editingId.value || !editForm.value.name.trim()) return
  const product = products.value.find((item) => Number(item.productId) === editingId.value)
  if (!product) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const attributes = Object.fromEntries(editForm.value.attributes
      .map((entry) => [entry.key.trim(), entry.value.trim()] as const)
      .filter(([key]) => key.length > 0))
    const saved = (await api.updateProduct(editingId.value, {
      expectedVersion: Number(product.version),
      name: editForm.value.name.trim(),
      spec: editForm.value.spec.trim(),
      category: editForm.value.category.trim() || undefined,
      aiProduct: editForm.value.aiProduct,
      entitlementKind: editForm.value.entitlementKind,
      entitlementPlanRef: editForm.value.entitlementPlanRef.trim() || undefined,
      images: editForm.value.images,
      attributes,
    })) as Record<string, any>
    if (Number(editForm.value.priceCents) !== Number(product.priceCents)) {
      await api.publishPrice({
        skuId: editingId.value,
        priceCents: Number(editForm.value.priceCents),
        expectedVersion: Number(editForm.value.priceVersion),
      })
    }
    message.value = `商品 #${editingId.value} 已保存（版本 ${saved.version ?? Number(product.version) + 1}）`
    editingId.value = null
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
      <label class="field"><span>品类</span><input v-model="category" placeholder="精选" /></label>
      <label class="field"><span>价格（分）</span><input v-model.number="priceCents" type="number" min="0" /></label>
      <label class="field"><span>权益类型</span>
        <select v-model="entitlementKind"><option value="NONE">NONE</option><option value="CREDIT">CREDIT</option><option value="SUBSCRIPTION">SUBSCRIPTION</option></select>
      </label>
      <label class="field"><span>套餐引用</span><input v-model="entitlementPlanRef" /></label>
      <label class="row"><input v-model="aiProduct" type="checkbox" /><span>AI 商品</span></label>
      <button class="btn" :disabled="busy || !name.trim()" @click="create">创建草稿</button>
      <button class="btn ghost" type="button" @click="addVariantDraft">添加规格选项</button>
    </div>
    <div v-if="variantDrafts.length" class="mt">
      <div class="row between"><h4>规格选项（SKU）</h4><small class="muted">名称如「活力橙 · 256GB」，价格以分为单位</small></div>
      <div v-for="(variant, index) in variantDrafts" :key="index" class="row mt">
        <input v-model="variant.name" placeholder="规格名称" />
        <input v-model="variant.spec" placeholder="规格描述" />
        <input v-model.number="variant.priceCents" type="number" min="0" placeholder="价格（分）" />
        <button class="btn ghost" type="button" @click="variantDrafts.splice(index, 1)">删除</button>
      </div>
    </div>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!products.length" title="暂无商品" hint="选择店铺后会显示商品列表。" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>ID</th><th>名称</th><th>品类</th><th>规格</th><th>SKU 选项</th><th>现价</th><th>状态</th><th>版本</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="product in products" :key="product.productId">
            <td>#{{ product.productId }}</td>
            <td>{{ product.name }}</td>
            <td>{{ product.category || '精选' }}</td>
            <td>{{ product.spec }}</td>
            <td>
              <div v-if="product.variants?.length" class="variant-tags">
                <span v-for="variant in product.variants" :key="variant.skuId" class="flag gray">
                  {{ variant.name }} · {{ formatMoney(Number(variant.priceCents)) }}
                </span>
              </div>
              <small v-else class="muted">默认规格</small>
            </td>
            <td>{{ formatMoney(Number(product.priceCents)) }}</td>
            <td><StatusBadge :status="product.status" /></td>
            <td>{{ product.version }}</td>
            <td>
              <div class="row">
                <button v-if="product.status === 'DRAFT'" class="btn ghost" :disabled="busy" @click="openEdit(product)">编辑</button>
                <button v-if="product.status === 'DRAFT'" class="btn ghost" :disabled="busy" @click="submit(product)">提交审核</button>
                <input v-model.number="priceEdits[Number(product.productId)]" type="number" min="0" style="width:110px" />
                <button class="btn ghost" :disabled="busy" @click="publishPrice(product)">更新价格</button>
                <button class="btn ghost" :disabled="busy" @click="openVariantPanel(Number(product.productId), Number(product.priceCents))">添加规格</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
  <section v-if="variantTarget" class="panel">
    <h3>为商品 #{{ variantTarget }} 添加规格</h3>
    <div class="field-row mt">
      <label class="field"><span>规格名称</span><input v-model="newVariant.name" placeholder="如 活力橙 · 256GB" /></label>
      <label class="field"><span>规格描述</span><input v-model="newVariant.spec" placeholder="如 活力橙 · 256GB" /></label>
      <label class="field"><span>价格（分）</span><input v-model.number="newVariant.priceCents" type="number" min="0" /></label>
      <button class="btn" type="button" :disabled="busy || !newVariant.name.trim()" @click="addVariant(variantTarget)">保存规格</button>
      <button class="btn ghost" type="button" @click="variantTarget = null">取消</button>
    </div>
  </section>
  <section v-if="editingId" class="panel">
    <div class="row between">
      <h3>编辑商品 #{{ editingId }}</h3>
      <div class="row">
        <button class="btn ghost" type="button" @click="closeEdit">取消</button>
        <button class="btn" type="button" :disabled="busy || !editForm.name.trim()" @click="saveEdit">保存商品</button>
      </div>
    </div>
    <div class="edit-layout mt">
      <div class="field-row">
        <label class="field"><span>名称</span><input v-model="editForm.name" /></label>
        <label class="field"><span>规格</span><input v-model="editForm.spec" /></label>
        <label class="field"><span>品类</span><input v-model="editForm.category" placeholder="精选" /></label>
        <label class="field"><span>价格（分）</span><input v-model.number="editForm.priceCents" type="number" min="0" /></label>
        <label class="field"><span>权益类型</span>
          <select v-model="editForm.entitlementKind">
            <option value="NONE">NONE</option><option value="CREDIT">CREDIT</option><option value="SUBSCRIPTION">SUBSCRIPTION</option>
          </select>
        </label>
        <label class="field"><span>套餐引用</span><input v-model="editForm.entitlementPlanRef" /></label>
        <label class="row"><input v-model="editForm.aiProduct" type="checkbox" /><span>AI 商品</span></label>
        <label class="field"><span>上传商品图</span>
          <input type="file" accept="image/png,image/jpeg,image/webp,image/gif" :disabled="busy" @change="uploadProductImage" />
        </label>
      </div>
      <div v-if="editForm.images.length" class="media-strip mt">
        <figure v-for="(url, index) in editForm.images" :key="url">
          <img :src="url" alt="商品图片" />
          <button class="btn ghost" type="button" @click="editForm.images.splice(index, 1)">移除</button>
        </figure>
      </div>
      <div class="mt">
        <div class="row between">
          <h4>商品属性</h4>
          <button class="btn ghost" type="button" @click="editForm.attributes.push({ key: '', value: '' })">添加属性</button>
        </div>
        <div v-for="(entry, index) in editForm.attributes" :key="index" class="row mt">
          <input v-model="entry.key" placeholder="属性名，如材质" />
          <input v-model="entry.value" placeholder="属性值，如 304 不锈钢" />
          <button class="btn ghost" type="button" @click="editForm.attributes.splice(index, 1)">删除</button>
        </div>
      </div>
      <article class="preview-panel mt">
        <small class="muted">买家端预览</small>
        <img v-if="editPreview.images.length" :src="editPreview.images[0]" alt="商品预览图" class="preview-image mt" />
        <h3 class="mt">{{ editPreview.name }}</h3>
        <p class="muted">{{ editPreview.category }} · {{ editPreview.spec }}</p>
        <b>{{ formatMoney(editPreview.priceCents) }}</b>
        <dl v-if="Object.keys(editPreview.attributes).length" class="mt">
          <div v-for="(value, key) in editPreview.attributes" :key="key" class="row between">
            <dt>{{ key }}</dt><dd>{{ value }}</dd>
          </div>
        </dl>
      </article>
    </div>
  </section>
</template>

<style scoped>
.edit-layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 280px;
  gap: 20px;
  align-items: start;
}
.media-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
}
.media-strip figure {
  margin: 0;
  display: grid;
  gap: 4px;
}
.media-strip img,
.preview-image {
  width: 96px;
  height: 96px;
  object-fit: cover;
  border-radius: 8px;
}
.preview-panel {
  border: 1px solid var(--border, #e5e7eb);
  border-radius: 12px;
  padding: 16px;
}
.preview-panel dl {
  display: grid;
  gap: 4px;
  margin: 0;
}
.variant-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  max-width: 260px;
  white-space: normal;
}
</style>

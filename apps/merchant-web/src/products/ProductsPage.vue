<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { MerchantApi, type Product, type ProductStatus } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import ProductArt from '../shared/ProductArt.vue'
import StatusPill from '../shared/StatusPill.vue'
import { describeFailure, money } from '../shared/format'
import { ApiError } from '../shared/api'

/**
 * The shop's products: draft → submit → platform review → published.
 *
 * <p>The list is read back from the server rather than remembered, so a draft
 * the merchant just made is reachable and a product the platform published
 * shows its new state. Submitting carries the version the row showed; a stale
 * one is refused, and the merchant re-reads instead of overwriting.
 *
 * <p>The merchant drafts and submits; publishing is the platform's decision and
 * is not offered here. A status of PENDING_REVIEW means the merchant has done
 * their part.
 */
const props = defineProps<{ api: MerchantApi; shopId: number }>()

const PRODUCT_TONES: Record<ProductStatus, 'seal' | 'amber' | 'pine' | 'slate'> = {
  DRAFT: 'slate',
  PENDING_REVIEW: 'amber',
  PUBLISHED: 'pine',
  DELISTED: 'slate',
}

const PRODUCT_LABELS: Record<ProductStatus, string> = {
  DRAFT: '草稿',
  PENDING_REVIEW: '待审核',
  PUBLISHED: '已上架',
  DELISTED: '已下架',
}

const products = ref<Product[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const loaded = ref(false)

const name = ref('')
const priceYuan = ref('')

const draftCount = computed(
  () => products.value.filter((p) => p.status === 'DRAFT').length,
)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    products.value = await props.api.listProducts(props.shopId)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    products.value = []
    error.value = message(failure, '商品加载失败')
  } finally {
    busy.value = false
  }
}

async function createDraft() {
  error.value = ''
  notice.value = ''
  if (name.value.trim() === '') {
    error.value = '请填写商品名称'
    return
  }
  const price = Number(priceYuan.value)
  if (!Number.isFinite(price) || price < 0) {
    error.value = '请填写有效的价格'
    return
  }
  busy.value = true
  try {
    await props.api.createProductDraft(props.shopId, name.value.trim(), Math.round(price * 100))
    notice.value = `已创建草稿：${name.value.trim()}`
    name.value = ''
    priceYuan.value = ''
    await load()
  } catch (failure) {
    error.value = message(failure, '商品草稿创建失败')
  } finally {
    busy.value = false
  }
}

async function submit(product: Product) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await props.api.submitProduct(product.productId, product.version)
    notice.value = `已提交审核：${product.name}`
    await load()
  } catch (failure) {
    const text = message(failure, '提交审核失败')
    // A stale row is the common refusal; re-read so the next click is right.
    // The re-read clears the banner at its top, so the refusal is set after it.
    if (failure instanceof ApiError && failure.status === 409) {
      await load()
    }
    error.value = text
  } finally {
    busy.value = false
  }
}

watch(() => props.shopId, load)
onMounted(load)
</script>

<template>
  <div class="products">
    <Feedback :error="error" :notice="notice" />

    <section class="section">
      <div class="section__head">
        <h2>新建商品</h2>
        <span class="section__hint">先存草稿，确认后提交平台审核</span>
      </div>
      <div class="toolbar">
        <label class="field grow">
          商品名称
          <input v-model="name" data-test="product-name" type="text" placeholder="例如：手冲滤杯 V60" />
        </label>
        <label class="field price">
          价格（元）
          <input v-model="priceYuan" data-test="product-price" type="text" inputmode="decimal" placeholder="0.00" />
        </label>
        <button type="button" class="btn-primary" data-test="create-product" :disabled="busy" @click="createDraft">
          创建草稿
        </button>
        <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
      </div>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>商品列表</h2>
        <span v-if="loaded" class="section__hint">
          共 {{ products.length }} 件<span v-if="draftCount > 0"> · {{ draftCount }} 件草稿待提交</span>
        </span>
      </div>

      <p v-if="loaded && products.length === 0 && !busy" class="empty" data-test="no-products">
        这个店铺还没有商品
        <span class="empty__hint">在上面创建一个草稿，再提交审核。</span>
      </p>

      <div v-else-if="products.length > 0" class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>编号</th>
              <th>商品</th>
              <th class="is-num">价格</th>
              <th>状态</th>
              <th class="is-actions">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="product in products" :key="product.productId" :data-test="`product-${product.productId}`">
              <td class="num is-muted">{{ product.productId }}</td>
              <td>
                <div class="cell-product">
                  <ProductArt :name="product.name" :id="product.productId" size="thumb" />
                  <span class="cell-product__name" data-test="product-row-name">{{ product.name }}</span>
                </div>
              </td>
              <td class="is-num price" data-test="product-row-price">¥{{ money(product.priceCents) }}</td>
              <td data-test="product-status">
                <StatusPill
                  :label="PRODUCT_LABELS[product.status] ?? product.status"
                  :tone="PRODUCT_TONES[product.status] ?? 'slate'"
                />
              </td>
              <td class="is-actions">
                <button
                  v-if="product.status === 'DRAFT' || product.status === 'DELISTED'"
                  type="button"
                  class="btn-primary"
                  :data-test="`submit-${product.productId}`"
                  :disabled="busy"
                  @click="submit(product)"
                >
                  提交审核
                </button>
                <span v-else-if="product.status === 'PENDING_REVIEW'" class="hint">等待平台审核</span>
                <span v-else class="hint">买家可见</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

<style scoped>
.products {
  max-width: 100%;
}

.grow {
  flex: 1 1 18rem;
}

.price {
  flex: 0 0 9rem;
}

.cell-product {
  display: flex;
  align-items: center;
  gap: 0.6rem;
  min-width: 0;
}

/*
 * On a narrow screen the wrapper scrolls rather than squeezing the name into a
 * three-line column and clipping the status pill.
 */
.table {
  min-width: 38rem;
}

.cell-product__name {
  min-width: 0;
}

/*
 * Below a phone width a table that scrolls sideways hides the submit button —
 * the one thing this page exists for. Each row becomes a small card instead.
 */
@media (max-width: 720px) {
  .table {
    min-width: 0;
  }

  .table thead {
    display: none;
  }

  .table,
  .table tbody,
  .table tr,
  .table td {
    display: block;
  }

  .table tr {
    display: grid;
    grid-template-columns: 1fr auto;
    grid-template-areas:
      'name name'
      'price status'
      'actions actions';
    gap: 0.45rem 0.75rem;
    padding: 0.85rem 0.9rem;
    border-bottom: 1px solid var(--rule);
  }

  .table tbody tr:last-child {
    border-bottom: none;
  }

  .table td {
    padding: 0;
    border: none;
  }

  .table td:first-child {
    display: none;
  }

  .table td:nth-child(2) {
    grid-area: name;
  }

  .table td:nth-child(3) {
    grid-area: price;
    text-align: left;
  }

  .table td:nth-child(4) {
    grid-area: status;
    justify-self: end;
  }

  .table td:nth-child(5) {
    grid-area: actions;
    text-align: right;
  }
}

.table .price {
  color: var(--brand);
  font-weight: 600;
}

.hint {
  color: var(--ink-3);
  font-size: 12.5px;
}
</style>

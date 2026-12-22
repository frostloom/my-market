<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import type { ProductView } from '@my-market/web-api-client'
import { newEventId } from '@my-market/web-telemetry'
import { EmptyState, ErrorNotice, LoadingState, formatMoney } from '@my-market/web-ui'
import { api, telemetry } from '../api'

interface HomeColumn {
  columnId: number
  name: string
  slug: string
  description: string
  products: ProductView[]
}
const products = ref<ProductView[]>([])
const columns = ref<HomeColumn[]>([])
const loading = ref(false)
const error = ref<unknown>(null)
const q = ref('')
const category = ref('')
const kind = ref('')
const sort = ref('default')
const offset = ref(0)
const limit = 12
const exposures = new Map<number, string>()

function recordExposures(rows: ProductView[]) {
  for (const product of rows) {
    if (exposures.has(product.productId)) continue
    const exposureId = newEventId('exp')
    exposures.set(product.productId, exposureId)
    telemetry.record('ProductExposed', {
      exposure_id: exposureId,
      product_id: product.productId,
      shop_id: product.shopId,
      merchant_id: product.merchantId ?? 0,
    })
  }
}
function onProductClick(product: ProductView) {
  const exposureId = exposures.get(product.productId)
  if (!exposureId) return
  telemetry.record('ProductClicked', {
    click_id: newEventId('clk'),
    exposure_id: exposureId,
    product_id: product.productId,
    shop_id: product.shopId,
    merchant_id: product.merchantId ?? 0,
  })
}
async function load(trackSearch = false) {
  loading.value = true
  error.value = null
  try {
    if (!columns.value.length) {
      columns.value = (await api.contentColumns()) as unknown as HomeColumn[]
    }
    products.value = await api.catalog({
      q: q.value || undefined,
      category: category.value.trim() || undefined,
      kind: kind.value || undefined,
      sort: sort.value,
      limit,
      offset: offset.value,
    })
    recordExposures([...columns.value.flatMap((column) => column.products ?? []), ...products.value])
    if (trackSearch) {
      telemetry.record('SearchPerformed', {
        search_id: newEventId('search'),
        result_count: products.value.length,
      })
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
function search() {
  offset.value = 0
  void load(true)
}
function move(delta: number) {
  offset.value = Math.max(0, offset.value + delta * limit)
  void load()
}
function artStyle(productId: number) {
  const col = productId % 3
  const row = Math.floor(productId / 3) % 3
  return { backgroundPosition: `${col * 50}% ${row * 50}%` }
}
watch([category, kind, sort], search)
onMounted(() => load(false))
</script>

<template>
  <section class="banner">
    <div class="cap">QUIET HOURS · MY MARKET</div>
    <h1>好物与 AI 权益，<br />在同一张订单里</h1>
    <p>浏览商品、领取优惠券，使用 AI 客服确认加购与售后。</p>
    <router-link class="btn" to="/assistant">打开 AI 客服</router-link>
  </section>

  <template v-for="column in columns" :key="column.columnId">
  <div v-if="column.products?.length" class="section">
    <div class="row between">
      <h2>{{ column.name }}</h2>
      <small class="muted">{{ column.description }}</small>
    </div>
    <div class="grid" style="--n: 4">
      <router-link
        v-for="product in column.products"
        :key="`${column.columnId}-${product.productId}`"
        class="card"
        :to="`/products/${product.productId}`"
        @click="onProductClick(product)"
      >
        <div class="pic" :style="artStyle(product.productId)"></div>
        <h3>{{ product.name }}</h3>
        <small v-if="product.category">{{ product.category }} · </small><small>{{ product.spec || product.entitlementKind }}</small>
        <div class="row between">
          <b>{{ formatMoney(product.priceCents) }}</b>
          <span class="muted">{{ product.shopName }}</span>
        </div>
      </router-link>
    </div>
  </div>
  </template>

  <div class="section">
    <div class="row between">
      <h2>全部商品</h2>
      <router-link class="more" to="/coupons">查看我的优惠券</router-link>
    </div>
    <form class="filters" @submit.prevent="search">
      <input v-model="q" class="input" placeholder="搜索商品、规格、品类或店铺" />
      <input v-model="category" class="input" aria-label="商品品类" placeholder="品类，例如 家居" />
      <select v-model="kind" aria-label="商品类型">
        <option value="">全部类型</option>
        <option value="NONE">实物商品</option>
        <option value="CREDIT">AI 余额</option>
        <option value="SUBSCRIPTION">月卡订阅</option>
      </select>
      <select v-model="sort" aria-label="排序">
        <option value="default">默认排序</option>
        <option value="newest">最新上架</option>
        <option value="price_asc">价格从低到高</option>
        <option value="price_desc">价格从高到低</option>
      </select>
      <button class="btn" type="submit">搜索</button>
    </form>
    <ErrorNotice :error="error" />
    <LoadingState v-if="loading" />
    <EmptyState v-else-if="!products.length" title="没有找到商品" hint="换个关键词或筛选条件再试试。" />
    <div v-else class="grid" style="--n: 4">
      <router-link
        v-for="product in products"
        :key="product.productId"
        class="card"
        :to="`/products/${product.productId}`"
        @click="onProductClick(product)"
      >
        <div class="pic" :style="artStyle(product.productId)"></div>
        <h3>{{ product.name }}</h3>
        <small v-if="product.category">{{ product.category }} · </small><small>{{ product.spec || product.entitlementKind }}</small>
        <div class="row between">
          <b>{{ formatMoney(product.priceCents) }}</b>
          <span class="muted">{{ product.shopName }}</span>
        </div>
        <small>库存 {{ product.availableStock }}</small>
      </router-link>
    </div>
    <div class="pager">
      <button class="btn ghost" :disabled="offset === 0 || loading" type="button" @click="move(-1)">上一页</button>
      <small>第 {{ Math.floor(offset / limit) + 1 }} 页</small>
      <button class="btn ghost" :disabled="products.length < limit || loading" type="button" @click="move(1)">下一页</button>
    </div>
  </div>
</template>

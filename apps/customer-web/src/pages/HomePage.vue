<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import type { ProductView } from '@my-market/web-api-client'
import { EmptyState, ErrorNotice, LoadingState, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const products = ref<ProductView[]>([])
const loading = ref(false)
const error = ref<unknown>(null)
const q = ref('')
const kind = ref('')
const sort = ref('default')
const offset = ref(0)
const limit = 12

async function load() {
  loading.value = true
  error.value = null
  try {
    products.value = await api.catalog({
      q: q.value || undefined,
      kind: kind.value || undefined,
      sort: sort.value,
      limit,
      offset: offset.value,
    })
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
function search() {
  offset.value = 0
  void load()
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
watch([kind, sort], search)
onMounted(load)
</script>

<template>
  <section class="banner">
    <div class="cap">QUIET HOURS · MY MARKET</div>
    <h1>好物与 AI 权益，<br />在同一张订单里</h1>
    <p>浏览商品、领取优惠券，使用 AI 客服确认加购与售后。</p>
    <router-link class="btn" to="/assistant">打开 AI 客服</router-link>
  </section>

  <div class="section">
    <div class="row between">
      <h2>全部商品</h2>
      <router-link class="more" to="/coupons">查看我的优惠券</router-link>
    </div>
    <form class="filters" @submit.prevent="search">
      <input v-model="q" class="input" placeholder="搜索商品、规格或店铺" />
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
      <router-link v-for="product in products" :key="product.productId" class="card" :to="`/products/${product.productId}`">
        <div class="pic" :style="artStyle(product.productId)"></div>
        <h3>{{ product.name }}</h3>
        <small>{{ product.spec || product.entitlementKind }}</small>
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

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { ProductView } from '@my-market/web-api-client'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney, formatDate } from '@my-market/web-ui'
import { api } from '../api'
import { operationId } from '../ids'

const route = useRoute()
const router = useRouter()
const product = ref<ProductView | null>(null)
const reviews = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)
const quantity = ref(1)
const busy = ref(false)
const message = ref('')
const favorite = ref(false)
const productId = computed(() => Number(route.params.productId))
const artStyle = computed(() => {
  const id = productId.value
  return { backgroundPosition: `${(id % 3) * 50}% ${(Math.floor(id / 3) % 3) * 50}%` }
})

async function load() {
  loading.value = true
  error.value = null
  try {
    product.value = await api.catalogDetail(productId.value)
    try {
      const favoriteIds = await api.favorites()
      favorite.value = favoriteIds.includes(productId.value)
    } catch {
      favorite.value = false
    }
    try {
      reviews.value = (await api.shopReviews(product.value.shopId)) as unknown as Array<Record<string, any>>
    } catch {
      reviews.value = []
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function toggleFavorite() {
  if (!product.value) return
  error.value = null
  try {
    if (favorite.value) {
      await api.removeFavorite(product.value.productId)
      favorite.value = false
    } else {
      await api.addFavorite(product.value.productId)
      favorite.value = true
    }
  } catch (caught) {
    error.value = caught
  }
}
async function addToCart() {
  if (!product.value) return
  busy.value = true
  message.value = ''
  error.value = null
  try {
    await api.addToCart({
      productId: product.value.productId,
      quantity: Math.max(1, quantity.value),
      operationId: operationId('cart'),
    })
    message.value = '已加入购物车'
    void router.push('/cart')
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
watch(productId, load)
onMounted(load)
</script>

<template>
  <LoadingState v-if="loading" />
  <ErrorNotice v-else-if="error && !product" :error="error" />
  <div v-else-if="product" class="product">
    <div>
      <div class="pic" :style="artStyle"></div>
    </div>
    <section class="buy">
      <div class="cap">{{ product.shopName || 'MY MARKET' }}</div>
      <h1>{{ product.name }}</h1>
      <p>{{ product.spec }}</p>
      <div class="row">
        <b class="num">{{ formatMoney(product.priceCents) }}</b>
        <StatusBadge :status="product.entitlementKind" :label="product.entitlementKind === 'NONE' ? '实物商品' : product.entitlementKind" />
      </div>
      <div class="field-row">
        <label class="field">
          <span>数量</span>
          <input v-model.number="quantity" type="number" min="1" :max="Math.max(1, product.availableStock)" />
        </label>
        <button class="btn" type="button" :disabled="busy || product.availableStock <= 0" @click="addToCart">
          {{ product.availableStock > 0 ? '加入购物车' : '暂时缺货' }}
        </button>
        <button class="btn ghost" type="button" @click="toggleFavorite">
          {{ favorite ? '已收藏' : '收藏' }}
        </button>
      </div>
      <p class="note">当前库存 {{ product.availableStock }}，价格版本 {{ product.priceVersion }}。</p>
      <ErrorNotice :error="error" />
      <p v-if="message" class="note">{{ message }}</p>
    </section>
  </div>
  <section class="section">
    <div class="row between"><h2>店铺评价</h2></div>
    <EmptyState v-if="!reviews.length" title="还没有已发布评价" />
    <div v-else class="stack">
      <article v-for="review in reviews" :key="review.reviewId" class="panel">
        <div class="row between">
          <b>评分 {{ review.rating }}</b>
          <StatusBadge :status="review.status" />
        </div>
        <p>{{ review.text || review.content }}</p>
        <div class="row between">
          <small>{{ formatDate(review.createdAt) }}</small>
          <router-link class="more" :to="`/reports?targetType=REVIEW&targetId=${Number(review.reviewId)}&shopId=${Number(review.shopId ?? product?.shopId ?? 0)}&contentVersion=${Number(review.version ?? 1)}`">举报</router-link>
        </div>
      </article>
    </div>
  </section>
</template>

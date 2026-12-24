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
const selectedImage = ref(0)
const selectedSkuId = ref<number | null>(null)
const productId = computed(() => Number(route.params.productId))
const images = computed(() => (product.value?.images ?? []).filter(Boolean))
const variants = computed(() => product.value?.variants ?? [])
const selectedVariant = computed(() =>
  variants.value.find((variant) => variant.skuId === selectedSkuId.value) ?? variants.value[0] ?? null,
)
const effectivePrice = computed(() => selectedVariant.value?.priceCents ?? product.value?.priceCents ?? 0)
const effectiveStock = computed(() => selectedVariant.value?.availableStock ?? product.value?.availableStock ?? 0)
const effectiveSpec = computed(() => selectedVariant.value?.spec || product.value?.spec || '')
const attributeEntries = computed(() => Object.entries(selectedVariant.value?.attributes ?? product.value?.attributes ?? {}))
const artStyle = computed(() => {
  const id = productId.value
  return { backgroundPosition: `${(id % 3) * 50}% ${(Math.floor(id / 3) % 3) * 50}%` }
})

async function load() {
  loading.value = true
  error.value = null
  try {
    product.value = await api.catalogDetail(productId.value)
    selectedImage.value = 0
    selectedSkuId.value = product.value.variants?.[0]?.skuId ?? product.value.skuId ?? null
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
      skuId: selectedVariant.value?.skuId ?? product.value.skuId,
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
    <div class="gallery">
      <img v-if="images.length" class="pic gallery-main" :src="images[selectedImage] || images[0]" :alt="product.name" />
      <div v-else class="pic" :style="artStyle"></div>
      <div v-if="images.length > 1" class="gallery-thumbs">
        <button
          v-for="(image, index) in images"
          :key="image"
          class="gallery-thumb"
          :class="{ active: index === selectedImage }"
          type="button"
          :aria-label="`查看第 ${index + 1} 张图片`"
          @click="selectedImage = index"
        >
          <img :src="image" :alt="`${product.name} 图片 ${index + 1}`" />
        </button>
      </div>
    </div>
    <section class="buy">
      <div class="cap">{{ product.shopName || '好物商城' }}</div>
      <h1>{{ product.name }}</h1>
      <p>{{ effectiveSpec }}</p>
      <div class="row">
        <b class="num">{{ formatMoney(effectivePrice) }}</b>
        <StatusBadge :status="product.entitlementKind" :label="product.entitlementKind === 'NONE' ? '实物商品' : product.entitlementKind" />
      </div>
      <div v-if="variants.length > 1" class="variant-list">
        <button
          v-for="variant in variants"
          :key="variant.skuId"
          class="variant-chip"
          :class="{ active: (selectedVariant?.skuId ?? product.skuId) === variant.skuId }"
          type="button"
          @click="selectedSkuId = variant.skuId"
        >
          <span>{{ variant.name }}</span>
          <small>{{ formatMoney(variant.priceCents) }}</small>
        </button>
      </div>
      <div class="field-row">
        <label class="field">
          <span>数量</span>
          <input v-model.number="quantity" type="number" min="1" :max="Math.max(1, effectiveStock)" />
        </label>
        <button class="btn" type="button" :disabled="busy || effectiveStock <= 0" @click="addToCart">
          {{ effectiveStock > 0 ? '加入购物车' : '暂时缺货' }}
        </button>
        <button class="btn ghost" type="button" @click="toggleFavorite">
          {{ favorite ? '已收藏' : '收藏' }}
        </button>
      </div>
      <p class="note">当前库存 {{ effectiveStock }}，价格版本 {{ selectedVariant?.priceVersion ?? product.priceVersion }}。</p>
      <dl v-if="attributeEntries.length" class="panel attributes">
        <div v-for="[key, value] in attributeEntries" :key="key" class="attribute">
          <dt>{{ key }}</dt>
          <dd>{{ value }}</dd>
        </div>
      </dl>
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
        <div v-if="review.images?.length" class="media-strip mt">
          <img v-for="url in review.images" :key="url" :src="url" alt="评价图片" />
        </div>
        <div class="row between">
          <small>{{ formatDate(review.createdAt) }}</small>
          <router-link class="more" :to="`/reports?targetType=REVIEW&targetId=${Number(review.reviewId)}&shopId=${Number(review.shopId ?? product?.shopId ?? 0)}&contentVersion=${Number(review.version ?? 1)}`">举报</router-link>
        </div>
      </article>
    </div>
  </section>
</template>

<style scoped>
.variant-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin: 14px 0 18px;
}
.variant-chip {
  display: grid;
  gap: 2px;
  padding: 9px 13px;
  border: 1px solid var(--rule);
  border-radius: 12px;
  background: #fff;
  color: var(--ink);
  text-align: left;
}
.variant-chip small {
  color: var(--muted);
}
.variant-chip.active {
  border-color: var(--pine);
  background: #fff4eb;
  color: #c2410c;
  box-shadow: 0 0 0 2px rgba(255, 80, 0, .12);
}
.gallery-main {
  display: block;
  width: 100%;
  object-fit: cover;
}
.gallery-thumbs {
  display: flex;
  gap: 8px;
  margin-top: 8px;
}
.gallery-thumb {
  width: 64px;
  height: 64px;
  padding: 0;
  border: 2px solid transparent;
  border-radius: 8px;
  overflow: hidden;
  cursor: pointer;
}
.gallery-thumb.active {
  border-color: currentColor;
}
.gallery-thumb img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}
.attributes {
  display: grid;
  gap: 6px;
  margin: 12px 0;
}
.attribute {
  display: flex;
  justify-content: space-between;
  gap: 12px;
}
.attribute dt {
  opacity: 0.7;
}
.attribute dd {
  margin: 0;
}

.media-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.media-strip img {
  width: 72px;
  height: 72px;
  object-fit: cover;
  border-radius: 8px;
}
</style>

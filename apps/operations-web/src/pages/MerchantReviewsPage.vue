<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'

const reviews = ref<Array<Record<string, any>>>([])
const loading = ref(false)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const replies = ref<Record<number, string>>({})

async function load() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    reviews.value = (await api.shopReviewQueue(Number(selectedShopId.value))) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function reply(review: Record<string, any>) {
  const text = (replies.value[Number(review.reviewId)] ?? '').trim()
  if (!text) {
    error.value = new Error('请填写回复内容')
    return
  }
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.replyReview(Number(review.reviewId), { reply: text, expectedVersion: Number(review.version) })
    message.value = '回复已保存'
    replies.value[Number(review.reviewId)] = ''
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
    <div><div class="cap">商家中心</div><h1>店铺评价</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }}</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!reviews.length" title="暂无评价" />
  <div v-else class="stack">
    <article v-for="review in reviews" :key="review.reviewId" class="panel">
      <div class="row between">
        <b>评价 #{{ review.reviewId }} · {{ review.rating }} 星</b>
        <StatusBadge :status="review.status" />
      </div>
      <p>{{ review.text }}</p>
      <p v-if="review.merchantReply" class="note">商家回复：{{ review.merchantReply }}</p>
      <div class="field-row">
        <label class="field"><span>回复</span><input v-model="replies[Number(review.reviewId)]" /></label>
        <button class="btn" :disabled="busy" @click="reply(review)">保存回复</button>
      </div>
    </article>
  </div>
</template>

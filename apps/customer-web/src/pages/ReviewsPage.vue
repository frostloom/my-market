<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'

const reviews = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref<number | null>(null)
const error = ref<unknown>(null)

async function load() {
  loading.value = true
  error.value = null
  try {
    reviews.value = (await api.myReviews()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function remove(review: Record<string, any>) {
  busy.value = Number(review.reviewId)
  error.value = null
  try {
    await api.deleteReview(Number(review.reviewId), Number(review.version))
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = null
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">评价</div><h1>我的评价</h1></div>
    <router-link class="btn ghost" to="/orders">去订单评价</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!reviews.length" title="还没有评价" hint="确认收货后，可在订单详情中发表评价。" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>评价号</th><th>评分</th><th>内容</th><th>图片</th><th>状态</th><th>商家回复</th><th></th></tr></thead>
        <tbody>
          <tr v-for="review in reviews" :key="review.reviewId">
            <td>#{{ review.reviewId }}</td>
            <td>{{ review.rating }}</td>
            <td>{{ review.text }}</td>
            <td>
              <div v-if="review.images?.length" class="media-strip">
                <img v-for="url in review.images" :key="url" :src="url" alt="评价图片" />
              </div>
              <span v-else>-</span>
            </td>
            <td><StatusBadge :status="review.status" /></td>
            <td>{{ review.merchantReply || '-' }}</td>
            <td><button class="btn ghost" :disabled="busy === Number(review.reviewId)" @click="remove(review)">删除</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

<style scoped>
.media-strip {
  display: flex;
  gap: 6px;
}
.media-strip img {
  width: 48px;
  height: 48px;
  object-fit: cover;
  border-radius: 6px;
}
</style>

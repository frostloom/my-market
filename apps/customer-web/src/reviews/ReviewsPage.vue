<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError } from '../shared/api'
import {
  listMyReviews,
  submitReview,
  withdrawReview,
  REVIEW_STATUS_LABELS,
  type Review,
} from './reviews'

/**
 * The buyer's reviews and the form to write one.
 *
 * <p>A review is submitted against a line, so the form asks for the order and
 * line ids the buyer was given. The page does not decide whether the line is
 * reviewable: the server refuses an undelivered line, an already-reviewed line
 * and another buyer's line, and the page shows that refusal instead of
 * pretending the review exists.
 *
 * <p>Withdrawal sends the version the list showed. A stale version is refused,
 * which is the point: a withdrawal must not overwrite a moderation decision
 * made since the page was drawn.
 */
const props = defineProps<{ api: ApiClient }>()

const reviews = ref<Review[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
/**
 * Whether the list read has answered.
 *
 * <p>An empty list and a failed read are different answers. Without this the
 * page says "还没有评价" while the request is in flight, and keeps saying it
 * after a failure — telling a buyer who has reviews that they have none.
 */
const loaded = ref(false)

const orderId = ref('')
const lineId = ref('')
const rating = ref(5)
const text = ref('')

async function load() {
  error.value = ''
  busy.value = true
  try {
    reviews.value = await listMyReviews(props.api)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '评价加载失败'
  } finally {
    busy.value = false
  }
}

async function submit() {
  error.value = ''
  notice.value = ''
  const order = Number(orderId.value)
  const line = Number(lineId.value)
  if (!Number.isInteger(order) || order <= 0 || !Number.isInteger(line) || line <= 0) {
    error.value = '请填写订单号和订单行号'
    return
  }
  busy.value = true
  try {
    await submitReview(props.api, order, line, rating.value, text.value)
    notice.value = '评价已提交，审核通过后展示'
    text.value = ''
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '评价提交失败'
  } finally {
    busy.value = false
  }
}

async function withdraw(review: Review) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await withdrawReview(props.api, review.reviewId, review.version)
    notice.value = '评价已删除'
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '删除失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="reviews">
    <h1>我的评价</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <section class="compose">
      <h2>写评价</h2>
      <label>
        订单号
        <input v-model="orderId" data-test="order-id" inputmode="numeric" />
      </label>
      <label>
        订单行号
        <input v-model="lineId" data-test="line-id" inputmode="numeric" />
      </label>
      <label>
        评分
        <select v-model.number="rating" data-test="rating">
          <option v-for="n in 5" :key="n" :value="n">{{ n }} 星</option>
        </select>
      </label>
      <label>
        评价
        <textarea v-model="text" data-test="text" rows="3" />
      </label>
      <button type="button" data-test="submit" :disabled="busy" @click="submit">提交</button>
    </section>

    <section>
      <h2>已发表</h2>
      <p v-if="loaded && reviews.length === 0 && !busy" data-test="no-reviews">还没有评价</p>
      <ul>
        <li v-for="review in reviews" :key="review.reviewId" data-test="review">
          <span data-test="review-rating">{{ review.rating }} 星</span>
          <span data-test="review-text">{{ review.text }}</span>
          <span data-test="review-status">
            {{ REVIEW_STATUS_LABELS[review.status] ?? review.status }}
          </span>
          <span v-if="review.verifiedPurchase" data-test="verified">已购买</span>
          <span v-if="review.merchantReply" data-test="reply">商家回复：{{ review.merchantReply }}</span>
          <button
            type="button"
            :data-test="`withdraw-${review.reviewId}`"
            :disabled="busy"
            @click="withdraw(review)"
          >
            删除
          </button>
        </li>
      </ul>
    </section>
  </main>
</template>

<style scoped>
.reviews {
  max-width: 48rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

.compose {
  display: grid;
  gap: 0.5rem;
  margin-bottom: 2rem;
}

label {
  display: grid;
  gap: 0.25rem;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}
</style>

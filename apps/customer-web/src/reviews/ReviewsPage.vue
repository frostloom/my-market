<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiClient, ApiError } from '../shared/api'
import {
  listMyReviews,
  submitReview,
  withdrawReview,
  REVIEW_STATUS_LABELS,
  type Review,
} from './reviews'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'

/**
 * The buyer's reviews and the form to write one.
 *
 * <p>A review is submitted against a line, so the form asks for the order and
 * line ids the buyer was given. The page does not decide whether the line is
 * reviewable: the server refuses an undelivered line, an already-reviewed line
 * and another buyer's line, and the page shows that refusal instead of
 * pretending the review exists.
 *
 * <p>The rating is a row of marks rather than a select: a buyer scoring a
 * purchase is doing one thing, and a dropdown makes it two. The value stays
 * as text beside the marks, so it is readable and announced.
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

const TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING_MODERATION: 'amber',
  PUBLISHED: 'pine',
  HIDDEN: 'slate',
  REJECTED: 'seal',
  REMOVED: 'slate',
}

const RATING_WORDS = ['', '很差', '较差', '一般', '满意', '非常满意']

const ratingWord = computed(() => RATING_WORDS[rating.value] ?? '')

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
  <div class="reviews">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>我的评价</h1>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <section class="section compose">
      <div class="section__head">
        <h2>写评价</h2>
        <span class="section__hint">收货后填写订单号与订单行号</span>
      </div>
      <div class="compose__fields">
        <label class="field">
          订单号
          <input v-model="orderId" data-test="order-id" inputmode="numeric" />
        </label>
        <label class="field">
          订单行号
          <input v-model="lineId" data-test="line-id" inputmode="numeric" />
        </label>
      </div>

      <fieldset class="stars">
        <legend class="stars__legend">评分</legend>
        <div class="stars__row" role="radiogroup" aria-label="评分">
          <button
            v-for="n in 5"
            :key="n"
            type="button"
            class="star"
            :class="{ 'is-on': n <= rating }"
            role="radio"
            :aria-checked="n === rating"
            :aria-label="`${n} 星`"
            :data-test="`rate-${n}`"
            @click="rating = n"
          >
            ★
          </button>
          <span class="stars__word" data-test="rating-word">{{ ratingWord }}</span>
        </div>
      </fieldset>

      <label class="field">
        评价内容
        <textarea v-model="text" data-test="text" rows="3" placeholder="说说这件商品怎么样" />
      </label>

      <div class="compose__actions">
        <button type="button" class="btn-primary" data-test="submit" :disabled="busy" @click="submit">
          提交评价
        </button>
      </div>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>已发表</h2>
      </div>
      <p v-if="loaded && reviews.length === 0 && !busy" class="empty" data-test="no-reviews">
        还没有评价
        <span class="empty__hint">确认收货后就能评价这一单。</span>
      </p>
      <ul v-else class="list">
        <li v-for="review in reviews" :key="review.reviewId" class="review" data-test="review">
          <div class="review__head">
            <span class="review__stars" :aria-label="`${review.rating} 星`" data-test="review-rating">
              <span v-for="n in 5" :key="n" class="review__star" :class="{ 'is-on': n <= review.rating }">★</span>
              <span class="review__value num">{{ review.rating }}</span>
            </span>
            <span data-test="review-status">
              <StatusPill
                :label="REVIEW_STATUS_LABELS[review.status] ?? review.status"
                :tone="TONES[review.status] ?? 'slate'"
              />
            </span>
            <span v-if="review.verifiedPurchase" class="pill pill--brand" data-test="verified">
              已验证购买
            </span>
            <button
              type="button"
              class="btn-quiet is-seal review__withdraw"
              :data-test="`withdraw-${review.reviewId}`"
              :disabled="busy"
              @click="withdraw(review)"
            >
              删除
            </button>
          </div>
          <p class="review__text" data-test="review-text">{{ review.text }}</p>
          <p v-if="review.merchantReply" class="review__reply" data-test="reply">
            商家回复：{{ review.merchantReply }}
          </p>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.reviews {
  max-width: 56rem;
}

.head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.compose__fields {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
}

.compose__fields .field {
  flex: 0 0 12rem;
}

.stars {
  margin: 0.9rem 0 0;
  padding: 0;
  border: none;
}

.stars__legend {
  padding: 0;
  color: var(--ink-2);
  font-size: 12px;
}

.stars__row {
  display: flex;
  align-items: center;
  gap: 0.15rem;
  margin-top: 0.25rem;
}

.star {
  height: auto;
  padding: 0 0.1rem;
  border: none;
  background: transparent;
  color: var(--rule-strong);
  font-size: 26px;
  line-height: 1;
}

.star.is-on {
  color: var(--brand);
}

.star:hover:not(:disabled) {
  border-color: transparent;
  background: transparent;
  color: var(--brand);
}

.stars__word {
  margin-left: 0.6rem;
  color: var(--ink-2);
  font-size: 13px;
}

.compose .field {
  margin-top: 0.9rem;
}

.compose__actions {
  display: flex;
  justify-content: flex-end;
  margin-top: 1rem;
}

.list {
  display: grid;
  gap: 0.75rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

.review {
  padding: 0.9rem 1rem;
  border: 1px solid var(--rule);
  border-radius: var(--radius-sm);
}

.review__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.6rem;
}

.review__stars {
  display: inline-flex;
  align-items: center;
  gap: 1px;
}

.review__star {
  color: var(--rule-strong);
  font-size: 15px;
}

.review__star.is-on {
  color: var(--brand);
}

.review__value {
  margin-left: 0.35rem;
  color: var(--ink-3);
  font-size: 12px;
}

.review__withdraw {
  margin-left: auto;
  height: 28px;
  font-size: 12.5px;
}

.review__text {
  margin-top: 0.55rem;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 14px;
}

.review__reply {
  margin-top: 0.5rem;
  padding: 0.5rem 0.7rem;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
  color: var(--ink-2);
  font-size: 13px;
}
</style>

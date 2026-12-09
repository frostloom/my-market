<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { MerchantApi, type Review, type ReviewStatus } from '../shared/api'
import { ApiError } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { describeFailure, timestamp } from '../shared/format'

/**
 * The shop's reviews, and the merchant's reply.
 *
 * <p>A merchant cannot publish, reject or hide a review — that is the
 * platform's decision, and a seller who could publish their own five stars
 * would make every rating worthless. What the merchant can do is answer, and
 * that is the one command on this page.
 *
 * <p>The reply sends the version the list showed, so a reply cannot overwrite a
 * moderation decision made since. A refusal is shown, not retried.
 */
const props = defineProps<{ api: MerchantApi; shopId: number }>()

const STATUS_LABELS: Record<string, string> = {
  PENDING_MODERATION: '待审核',
  PUBLISHED: '已发布',
  HIDDEN: '已隐藏',
  REJECTED: '已驳回',
  REMOVED: '已删除',
}

const TONES: Record<ReviewStatus, 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING_MODERATION: 'amber',
  PUBLISHED: 'pine',
  HIDDEN: 'slate',
  REJECTED: 'seal',
  REMOVED: 'slate',
}

const reviews = ref<Review[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const loaded = ref(false)
/** The review whose reply box is open. */
const replying = ref<number | null>(null)
const replyText = ref('')

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    reviews.value = await props.api.listReviews(props.shopId)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    reviews.value = []
    error.value = message(failure, '评价加载失败')
  } finally {
    busy.value = false
  }
}

function beginReply(review: Review) {
  replying.value = review.reviewId
  replyText.value = review.merchantReply ?? ''
}

async function reply(review: Review) {
  error.value = ''
  notice.value = ''
  const text = replyText.value.trim()
  if (text === '') {
    error.value = '请填写回复内容'
    return
  }
  busy.value = true
  try {
    await props.api.replyToReview(review.reviewId, text, review.version)
    notice.value = `已回复评价 #${review.reviewId}`
    replying.value = null
    replyText.value = ''
    await load()
  } catch (failure) {
    const text = message(failure, '回复失败')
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
  <div class="shop-reviews">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>评价</h1>
      <span class="section__hint">发布与隐藏由平台决定；商家可以回复</span>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <p v-if="loaded && reviews.length === 0 && !busy" class="empty" data-test="no-reviews">
      这个店铺还没有评价
      <span class="empty__hint">买家确认收货后写下的评价会出现在这里。</span>
    </p>

    <ul v-else class="list">
      <li v-for="review in reviews" :key="review.reviewId" class="review" data-test="review">
        <div class="review__head">
          <span class="review__stars" :aria-label="`${review.rating} 星`">
            <span
              v-for="n in 5"
              :key="n"
              class="review__star"
              :class="{ 'is-on': n <= review.rating }"
              aria-hidden="true"
            >★</span>
            <span class="num review__value">{{ review.rating }}</span>
          </span>
          <span data-test="review-status">
            <StatusPill
              :label="STATUS_LABELS[review.status] ?? review.status"
              :tone="TONES[review.status] ?? 'slate'"
            />
          </span>
          <span v-if="review.verifiedPurchase" class="pill pill--brand">已验证购买</span>
          <span class="review__id num">#{{ review.reviewId }}</span>
        </div>

        <p class="review__text" data-test="review-text">{{ review.text }}</p>

        <p v-if="review.merchantReply && replying !== review.reviewId" class="review__reply" data-test="merchant-reply">
          商家回复：{{ review.merchantReply }}
        </p>

        <div v-if="replying === review.reviewId" class="reply">
          <textarea
            v-model="replyText"
            :data-test="`reply-text-${review.reviewId}`"
            rows="2"
            placeholder="回复这位买家"
            aria-label="回复内容"
          />
          <div class="reply__actions">
            <button
              type="button"
              class="btn-primary"
              :data-test="`send-reply-${review.reviewId}`"
              :disabled="busy"
              @click="reply(review)"
            >
              发送回复
            </button>
            <button type="button" class="btn-quiet" :disabled="busy" @click="replying = null">
              取消
            </button>
          </div>
        </div>
        <button
          v-else
          type="button"
          class="btn-quiet"
          :data-test="`reply-${review.reviewId}`"
          :disabled="busy"
          @click="beginReply(review)"
        >
          {{ review.merchantReply ? '修改回复' : '回复' }}
        </button>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.shop-reviews {
  max-width: 60rem;
}

.head {
  display: flex;
  align-items: baseline;
  gap: 0.75rem;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.head .btn-quiet {
  margin-left: auto;
}

.list {
  display: grid;
  gap: 0.75rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

.review {
  padding: 1rem 1.1rem;
  border-radius: var(--radius);
  background: var(--surface);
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

.review__id {
  margin-left: auto;
  color: var(--ink-3);
  font-size: 12px;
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

.reply {
  margin-top: 0.6rem;
}

.reply textarea {
  width: 100%;
}

.reply__actions {
  display: flex;
  justify-content: flex-end;
  gap: 0.4rem;
  margin-top: 0.5rem;
}

.review > .btn-quiet {
  margin-top: 0.5rem;
  height: 28px;
  font-size: 12.5px;
}
</style>

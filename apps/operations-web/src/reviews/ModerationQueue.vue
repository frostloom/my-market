<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import {
  BUYER_REVIEW_STATUS_LABELS,
  listModerationQueue,
  moderate,
  type BuyerReview,
  type ModerationAction,
} from './reviews'

/**
 * The platform's review moderation queue.
 *
 * <p>Every shop's pending reviews, and the three decisions the platform owns:
 * publish, reject, hide. The merchant cannot make any of them — a seller that
 * could publish its own reviews would make every rating worthless — and the
 * page does not offer them to a caller the server would refuse.
 *
 * <p>Each decision sends the version the queue showed. A stale one comes back
 * as a 409, and the page reloads rather than retrying blind: another operator
 * has already decided, and the row on screen is no longer the row to act on.
 */
const props = defineProps<{ api: OperationsApi }>()

const reviews = ref<BuyerReview[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const reason = ref('')
/**
 * Whether the queue read has answered.
 *
 * <p>Without it the page says "暂无待审核评价" while the request is still in
 * flight, and — worse — says it when the read failed. An empty queue and an
 * unreachable one are different answers, and only the first is safe to show as
 * "nothing to do".
 */
const loaded = ref(false)

async function load() {
  error.value = ''
  busy.value = true
  try {
    reviews.value = await listModerationQueue(props.api)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '审核队列加载失败'
  } finally {
    busy.value = false
  }
}

async function decide(review: BuyerReview, action: ModerationAction) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await moderate(props.api, review.reviewId, action, review.version, reason.value || undefined)
    notice.value = `评价 ${review.reviewId} 已${action === 'PUBLISH' ? '发布' : action === 'REJECT' ? '驳回' : '隐藏'}`
    reason.value = ''
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '审核失败'
    if (failure instanceof ApiError && failure.status === 409) {
      // The row moved under this operator. Reload so the next decision is made
      // against what is actually stored, not the stale row still on screen.
      await load()
    }
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="moderation">
    <h1>评价审核</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <label class="reason">
      审核备注（驳回、隐藏时填写）
      <input v-model="reason" data-test="reason" />
    </label>

    <p v-if="loaded && reviews.length === 0 && !busy" data-test="no-reviews">暂无待审核评价</p>

    <ul>
      <li v-for="review in reviews" :key="review.reviewId" data-test="review">
        <span data-test="review-id">{{ review.reviewId }}</span>
        <span data-test="review-shop">店铺 {{ review.shopId }}</span>
        <span data-test="review-rating">{{ review.rating }} 星</span>
        <span data-test="review-text">{{ review.text }}</span>
        <span data-test="review-status">
          {{ BUYER_REVIEW_STATUS_LABELS[review.status] ?? review.status }}
        </span>
        <span v-if="review.verifiedPurchase" data-test="verified">已验证购买</span>
        <button
          type="button"
          :data-test="`publish-${review.reviewId}`"
          :disabled="busy"
          @click="decide(review, 'PUBLISH')"
        >
          发布
        </button>
        <button
          type="button"
          :data-test="`reject-${review.reviewId}`"
          :disabled="busy"
          @click="decide(review, 'REJECT')"
        >
          驳回
        </button>
      </li>
    </ul>
  </main>
</template>

<style scoped>
.moderation {
  max-width: 56rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

.reason {
  display: grid;
  gap: 0.25rem;
  margin-bottom: 1.5rem;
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

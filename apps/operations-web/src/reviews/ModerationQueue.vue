<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import { describeFailure } from '../shared/format'
import RatingMark from '../shared/RatingMark.vue'
import StatusPill from '../shared/StatusPill.vue'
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
 *
 * <p>The review text is the evidence, so it gets the widest column and keeps
 * its own line breaks; everything else on the row is a label beside it.
 */
const props = defineProps<{ api: OperationsApi }>()

const TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING_MODERATION: 'seal',
  PUBLISHED: 'pine',
  HIDDEN: 'slate',
  REJECTED: 'slate',
  REMOVED: 'slate',
}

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
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '审核队列加载失败'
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
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '审核失败'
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
  <div class="moderation">
    <Feedback :error="error" :notice="notice" />

    <div class="toolbar">
      <label class="field reason">
        审核备注
        <input v-model="reason" data-test="reason" placeholder="驳回或隐藏时填写，写入审核记录" />
      </label>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <p v-if="loaded && reviews.length === 0 && !busy" class="empty" data-test="no-reviews">
      暂无待审核评价
      <span class="empty__hint">买家确认收货后写下的评价会先到这里。</span>
    </p>

    <div v-else-if="reviews.length > 0" class="table-wrap">
      <table class="table">
        <thead>
          <tr>
            <th>编号</th>
            <th>店铺</th>
            <th>评分</th>
            <th>评价内容</th>
            <th>状态</th>
            <th class="is-actions">审核</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="review in reviews" :key="review.reviewId" data-test="review">
            <td class="num is-id" data-test="review-id">{{ review.reviewId }}</td>
            <td class="num" data-test="review-shop">{{ review.shopId }}</td>
            <td data-test="review-rating">
              <!-- The component carries the value as text and its aria-label. -->
              <RatingMark :rating="review.rating" />
            </td>
            <td class="is-wrap">
              <p class="review-text" data-test="review-text">{{ review.text }}</p>
              <p v-if="review.verifiedPurchase" class="verified" data-test="verified">已验证购买</p>
            </td>
            <td data-test="review-status">
              <StatusPill
                :label="BUYER_REVIEW_STATUS_LABELS[review.status] ?? review.status"
                :tone="TONES[review.status] ?? 'slate'"
              />
            </td>
            <td class="is-actions">
              <button
                type="button"
                class="btn-primary"
                :data-test="`publish-${review.reviewId}`"
                :disabled="busy"
                @click="decide(review, 'PUBLISH')"
              >
                发布
              </button>
              <button
                type="button"
                class="btn-quiet is-seal"
                :data-test="`reject-${review.reviewId}`"
                :disabled="busy"
                @click="decide(review, 'REJECT')"
              >
                驳回
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<style scoped>
.moderation {
  max-width: 72rem;
}

.reason {
  flex: 1 1 22rem;
}

.review-text {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.verified {
  display: inline-block;
  margin-top: 0.3rem;
  padding: 0.02em 0.45em;
  border: 1px solid var(--pine-soft);
  border-radius: 999px;
  background: var(--pine-soft);
  color: var(--pine);
  font-size: 11px;
}
</style>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError, yuan } from '../shared/api'
import { claimCoupon, listWelfare, type Coupon, type CouponOffer } from './welfare'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'

/**
 * The buyer's coupons.
 *
 * <p>Two lists: what the buyer holds, and what the platform offers. The offer's
 * {@code claimable} is the server's answer about this buyer — already held, out
 * of its window, or sold out — so the page draws a button only when the server
 * says a claim would be accepted, and says why otherwise rather than showing a
 * button that fails.
 *
 * <p>Claiming is a write and the server's claim is idempotent on the operation
 * id, which the module mints per click. A refusal is shown, not swallowed: a
 * page that claimed success would have the buyer waiting for a discount that is
 * not coming.
 */
const props = defineProps<{ api: ApiClient }>()

const coupons = ref<Coupon[]>([])
const offers = ref<CouponOffer[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const loaded = ref(false)

async function load() {
  error.value = ''
  busy.value = true
  try {
    const welfare = await listWelfare(props.api)
    coupons.value = welfare.coupons
    offers.value = welfare.offers
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '优惠券加载失败'
  } finally {
    busy.value = false
  }
}

async function claim(offer: CouponOffer) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await claimCoupon(props.api, offer.templateId)
    notice.value = `已领取：${offer.title}`
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '领取失败'
  } finally {
    busy.value = false
  }
}

const STATUS_LABELS: Record<Coupon['status'], string> = {
  AVAILABLE: '可用',
  LOCKED: '已锁定',
  REDEEMED: '已使用',
  EXPIRED: '已过期',
  VOIDED: '已作废',
}

const STATUS_TONES: Record<Coupon['status'], 'brand' | 'amber' | 'slate'> = {
  AVAILABLE: 'brand',
  LOCKED: 'amber',
  REDEEMED: 'slate',
  EXPIRED: 'slate',
  VOIDED: 'slate',
}

onMounted(load)
</script>

<template>
  <div class="welfare">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>优惠券</h1>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <section class="section">
      <div class="section__head">
        <h2>可领取</h2>
        <span class="section__hint">领到的券在结算时使用</span>
      </div>
      <p v-if="loaded && offers.length === 0 && !busy" class="empty" data-test="no-offers">
        暂无可领取的优惠券
        <span class="empty__hint">平台做活动时会在这里放出。</span>
      </p>
      <ul v-else class="coupons">
        <li v-for="offer in offers" :key="offer.templateId" class="coupon" data-test="offer">
          <span class="coupon__amount num" data-test="offer-discount">
            <span class="coupon__yuan">¥</span>{{ yuan(offer.discountCents) }}
          </span>
          <span class="coupon__title" data-test="offer-title">{{ offer.title }}</span>
          <button
            v-if="offer.claimable"
            type="button"
            class="btn-primary coupon__action"
            :data-test="`claim-${offer.templateId}`"
            :disabled="busy"
            @click="claim(offer)"
          >
            领取
          </button>
          <span v-else class="coupon__unavailable" data-test="offer-unavailable">
            {{ offer.claimedBySubject ? '已领取' : '暂不可领' }}
          </span>
        </li>
      </ul>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>我的券</h2>
      </div>
      <p v-if="loaded && coupons.length === 0 && !busy" class="empty" data-test="no-coupons">
        还没有优惠券
        <span class="empty__hint">先在上面领一张。</span>
      </p>
      <ul v-else class="coupons">
        <li v-for="coupon in coupons" :key="coupon.couponId" class="coupon" data-test="coupon">
          <span class="coupon__title" data-test="coupon-title">{{ coupon.title }}</span>
          <span data-test="coupon-status">
            <StatusPill
              :label="STATUS_LABELS[coupon.status] ?? coupon.status"
              :tone="STATUS_TONES[coupon.status] ?? 'slate'"
            />
          </span>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.welfare {
  max-width: 52rem;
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

.coupons {
  display: grid;
  gap: 0.6rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

/*
 * A coupon reads as a ticket: the amount on a warm band, the title beside it,
 * and the action at the right edge.
 */
.coupon {
  display: flex;
  align-items: center;
  gap: 0.85rem;
  padding: 0.7rem 0.9rem;
  border: 1px solid var(--brand-line);
  border-radius: var(--radius-sm);
  background: var(--brand-soft);
}

.coupon__amount {
  flex: none;
  min-width: 5.5rem;
  color: var(--brand);
  font-size: 24px;
  font-weight: 600;
}

.coupon__yuan {
  margin-right: 0.1em;
  font-size: 14px;
}

.coupon__title {
  flex: 1;
  min-width: 0;
  font-size: 14px;
}

.coupon__action {
  height: 32px;
  font-size: 13px;
}

.coupon__unavailable {
  color: var(--ink-3);
  font-size: 12.5px;
}
</style>

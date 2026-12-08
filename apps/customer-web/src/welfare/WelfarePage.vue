<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError } from '../shared/api'
import { claimCoupon, listWelfare, type Coupon, type CouponOffer } from './welfare'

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

async function load() {
  error.value = ''
  busy.value = true
  try {
    const welfare = await listWelfare(props.api)
    coupons.value = welfare.coupons
    offers.value = welfare.offers
  } catch (failure) {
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

onMounted(load)
</script>

<template>
  <main class="welfare">
    <h1>优惠券</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <section>
      <h2>可领取</h2>
      <p v-if="offers.length === 0 && !busy" data-test="no-offers">暂无可领取的优惠券</p>
      <ul>
        <li v-for="offer in offers" :key="offer.templateId" data-test="offer">
          <span data-test="offer-title">{{ offer.title }}</span>
          <span data-test="offer-discount">¥{{ (offer.discountCents / 100).toFixed(2) }}</span>
          <button
            v-if="offer.claimable"
            type="button"
            :data-test="`claim-${offer.templateId}`"
            :disabled="busy"
            @click="claim(offer)"
          >
            领取
          </button>
          <span v-else data-test="offer-unavailable">
            {{ offer.claimedBySubject ? '已领取' : '暂不可领' }}
          </span>
        </li>
      </ul>
    </section>

    <section>
      <h2>我的券</h2>
      <p v-if="coupons.length === 0 && !busy" data-test="no-coupons">还没有优惠券</p>
      <ul>
        <li v-for="coupon in coupons" :key="coupon.couponId" data-test="coupon">
          <span data-test="coupon-title">{{ coupon.title }}</span>
          <span data-test="coupon-status">{{ STATUS_LABELS[coupon.status] ?? coupon.status }}</span>
        </li>
      </ul>
    </section>
  </main>
</template>

<style scoped>
.welfare {
  max-width: 48rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}
</style>

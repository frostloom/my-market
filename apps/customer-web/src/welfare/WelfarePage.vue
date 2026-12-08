<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError } from '../shared/api'
import { claimCoupon, listCoupons, type Coupon } from './welfare'

/**
 * The buyer's coupons.
 *
 * <p>Claiming is a write and the server's claim is idempotent on the operation
 * id, which the module mints per click. A refusal — already claimed, expired,
 * not offered — is shown, not swallowed: a page that claimed success would have
 * the buyer waiting for a discount that is not coming.
 */
const props = defineProps<{ api: ApiClient }>()

const coupons = ref<Coupon[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)

async function load() {
  error.value = ''
  busy.value = true
  try {
    coupons.value = await listCoupons(props.api)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '优惠券加载失败'
  } finally {
    busy.value = false
  }
}

async function claim(coupon: Coupon) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await claimCoupon(props.api, coupon.couponId)
    notice.value = `已领取：${coupon.title}`
    coupons.value = await listCoupons(props.api)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '领取失败'
  } finally {
    busy.value = false
  }
}

const STATUS_LABELS: Record<Coupon['status'], string> = {
  AVAILABLE: '可领取',
  RESERVED: '已锁定',
  REDEEMED: '已使用',
  EXPIRED: '已过期',
}

onMounted(load)
</script>

<template>
  <main class="welfare">
    <h1>优惠券</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <p v-if="coupons.length === 0 && !busy" data-test="no-coupons">暂无可领取的优惠券</p>

    <ul>
      <li v-for="coupon in coupons" :key="coupon.couponId" data-test="coupon">
        <span data-test="coupon-title">{{ coupon.title }}</span>
        <span data-test="coupon-status">{{ STATUS_LABELS[coupon.status] ?? coupon.status }}</span>
        <button
          v-if="coupon.status === 'AVAILABLE'"
          type="button"
          :data-test="`claim-${coupon.couponId}`"
          :disabled="busy"
          @click="claim(coupon)"
        >
          领取
        </button>
      </li>
    </ul>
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

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { newEventId } from '@my-market/web-telemetry'
import { api, telemetry } from '../api'
import { operationId } from '../ids'

const coupons = ref<Array<Record<string, any>>>([])
const offers = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref<number | null>(null)
const error = ref<unknown>(null)
const message = ref('')

async function load() {
  loading.value = true
  error.value = null
  try {
    const data = (await api.coupons()) as { coupons?: Array<Record<string, any>>; offers?: Array<Record<string, any>> }
    coupons.value = data.coupons ?? []
    offers.value = data.offers ?? []
    for (const offer of offers.value) {
      telemetry.record('CouponOfferExposed', {
        exposure_id: newEventId('cexp'),
        coupon_template_id: Number(offer.templateId),
        shop_id: 0,
      })
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function claim(templateId: number) {
  busy.value = templateId
  error.value = null
  message.value = ''
  try {
    await api.claimCoupon(templateId, operationId('coupon'))
    message.value = '领取成功'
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
    <div><div class="cap">优惠券</div><h1>领券与我的券</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <h3>可领取</h3>
      <EmptyState v-if="!offers.length" title="暂无可领优惠券" />
      <div v-else class="grid mt" style="--n: 3">
        <div v-for="offer in offers" :key="offer.templateId" class="panel" style="margin:0">
          <b>{{ offer.title }}</b>
          <div class="num">{{ formatMoney(Number(offer.discountCents)) }}</div>
          <button class="btn" :disabled="!offer.claimable || busy === offer.templateId" @click="claim(Number(offer.templateId))">
            {{ offer.claimable ? '领取' : offer.claimedBySubject ? '已领取' : '不可领取' }}
          </button>
        </div>
      </div>
    </section>
    <section class="panel">
      <h3>我的优惠券</h3>
      <EmptyState v-if="!coupons.length" title="还没有优惠券" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>券号</th><th>标题</th><th>状态</th></tr></thead>
          <tbody>
            <tr v-for="coupon in coupons" :key="coupon.couponId">
              <td>#{{ coupon.couponId }}</td>
              <td>{{ coupon.title }}</td>
              <td><StatusBadge :status="coupon.status" /></td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>

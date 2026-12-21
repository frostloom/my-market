<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

interface SeckillActivity {
  id: number
  goods?: Record<string, any>
  seckill_price_cent: number
  remain: number
  start_at?: string
  end_at?: string
  status?: string
}

const VOUCHER_KEY = 'my-market.seckill.vouchers'
const activities = ref<SeckillActivity[]>([])
const loading = ref(true)
const busy = ref<number | null>(null)
const error = ref<unknown>(null)
const notice = ref('')
const activeActivityId = ref<number | null>(null)
const reservation = ref<Record<string, any> | null>(null)
const vouchers = ref<Record<string, string>>(readVouchers())

function readVouchers(): Record<string, string> {
  try {
    const raw = localStorage.getItem(VOUCHER_KEY)
    return raw ? JSON.parse(raw) as Record<string, string> : {}
  } catch {
    return {}
  }
}
function saveVoucher(activityId: number, voucher: string) {
  vouchers.value = { ...vouchers.value, [String(activityId)]: voucher }
  try { localStorage.setItem(VOUCHER_KEY, JSON.stringify(vouchers.value)) } catch { /* storage unavailable */ }
}

function statusLabel(status: unknown): string {
  const labels: Record<string, string> = {
    queued: '排队中',
    pending_payment: '待支付',
    paid: '已支付',
    fulfilled: '已履约',
    timeout: '支付超时',
    cancelled: '已取消',
    sold_out: '已抢完',
  }
  return labels[String(status ?? '')] ?? String(status ?? '处理中')
}
function goodsName(activity: SeckillActivity): string {
  return String(activity.goods?.name ?? activity.goods?.productName ?? `商品 #${activity.goods?.id ?? activity.goods?.productId ?? activity.id}`)
}
function goodsSpec(activity: SeckillActivity): string {
  return String(activity.goods?.spec ?? activity.goods?.description ?? '')
}
function shouldPoll(activityId: number): boolean {
  return activeActivityId.value === activityId && Boolean(vouchers.value[String(activityId)])
}
async function load() {
  loading.value = true
  error.value = null
  try {
    activities.value = (await api.seckillActivities()) as unknown as SeckillActivity[]
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function buy(activity: SeckillActivity) {
  busy.value = activity.id
  error.value = null
  notice.value = ''
  try {
    const result = (await api.buySeckill(Number(activity.id))) as Record<string, any>
    const voucher = String(result.voucher ?? '')
    if (voucher) {
      saveVoucher(Number(activity.id), voucher)
      activeActivityId.value = Number(activity.id)
      notice.value = '已进入抢购队列，请稍候查看结果。'
      await refreshReservation(activity)
    } else {
      notice.value = '抢购请求已提交，请稍候在订单中查看结果。'
    }
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = null
  }
}
async function refreshReservation(activity: SeckillActivity | number) {
  const activityId = typeof activity === 'number' ? activity : Number(activity.id)
  busy.value = activityId
  error.value = null
  if (activeActivityId.value !== activityId || reservation.value?.activityId !== activityId) {
    reservation.value = null
  }
  try {
    activeActivityId.value = activityId
    const current = (await api.seckillReservation(activityId)) as Record<string, any>
    if (current.voucher) saveVoucher(activityId, String(current.voucher))
    if (current.voucher && !current.status) {
      const voucher = (await api.seckillVoucher(String(current.voucher))) as Record<string, any>
      reservation.value = { ...current, ...voucher, activityId }
    } else {
      reservation.value = { ...current, activityId }
    }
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
    <div><div class="cap">逛商城</div><h1>限时秒杀</h1></div>
    <button class="btn ghost" type="button" :disabled="loading" @click="load">刷新活动</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="notice" class="note">{{ notice }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!activities.length" title="暂无秒杀活动" hint="活动开始后会显示在这里。" />
  <div v-else class="grid" style="--n: 3">
    <article v-for="activity in activities" :key="activity.id" class="panel" style="margin:0">
      <div class="row between">
        <b>{{ goodsName(activity) }}</b>
        <StatusBadge :status="activity.status || (activity.remain > 0 ? 'ACTIVE' : 'SOLD_OUT')" :label="activity.status || (activity.remain > 0 ? '进行中' : '已抢完')" />
      </div>
      <p>{{ goodsSpec(activity) }}</p>
      <div class="row between">
        <b class="num">{{ formatMoney(Number(activity.seckill_price_cent)) }}</b>
        <small>剩余 {{ activity.remain }} 件</small>
      </div>
      <small v-if="activity.start_at || activity.end_at" class="muted">
        {{ formatDate(activity.start_at) }} - {{ formatDate(activity.end_at) }}
      </small>
      <div class="row mt">
        <button class="btn" type="button" :disabled="busy === activity.id || activity.remain <= 0" @click="buy(activity)">
          {{ activity.remain > 0 ? '立即抢购' : '已抢完' }}
        </button>
        <button
          v-if="vouchers[String(activity.id)]"
          class="btn ghost"
          type="button"
          :disabled="busy === activity.id"
          @click="refreshReservation(activity)"
        >
          查看抢购结果
        </button>
      </div>
      <div v-if="shouldPoll(Number(activity.id)) && reservation" class="note mt">
        <div class="row between">
          <b>抢购结果</b>
          <StatusBadge :status="String(reservation.status ?? 'queued')" :label="statusLabel(reservation.status)" />
        </div>
        <p>凭证：{{ reservation.voucher || vouchers[String(activity.id)] }}</p>
        <p v-if="reservation.order_no">订单号：{{ reservation.order_no }}</p>
        <div class="row">
          <button class="btn ghost" type="button" :disabled="busy === activity.id" @click="refreshReservation(activity)">刷新结果</button>
          <router-link v-if="reservation.order_no" class="btn ghost" to="/orders">查看我的订单</router-link>
        </div>
      </div>
    </article>
  </div>
</template>

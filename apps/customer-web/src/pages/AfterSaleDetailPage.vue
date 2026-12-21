<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const route = useRoute()
const item = ref<Record<string, any> | null>(null)
const loading = ref(true)
const error = ref<unknown>(null)
const requestId = computed(() => Number(route.params.requestId))

const statusSteps = [
  { key: 'REQUESTED', label: '已提交申请' },
  { key: 'REFUNDING', label: '商家已同意，退款处理中' },
  { key: 'SUCCEEDED', label: '退款完成' },
]
const statusOrder = ['REQUESTED', 'REFUNDING', 'REFUND_UNKNOWN', 'SUCCEEDED']
const currentIndex = computed(() => {
  const status = String(item.value?.status ?? '')
  if (status === 'REJECTED' || status === 'CANCELLED') return 0
  return Math.max(0, statusOrder.indexOf(status))
})
const terminalRejected = computed(() => ['REJECTED', 'CANCELLED'].includes(String(item.value?.status ?? '')))

async function load() {
  loading.value = true
  error.value = null
  try {
    item.value = (await api.afterSale(requestId.value)) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
watch(requestId, load, { immediate: true })
</script>

<template>
  <div class="heading">
    <div><div class="cap">售后</div><h1>售后详情 #{{ requestId }}</h1></div>
    <router-link class="btn ghost" to="/after-sales">返回售后列表</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <template v-else-if="item">
    <section class="metrics">
      <div class="grid" style="--n: 4">
        <div class="stat"><small>状态</small><div class="num"><StatusBadge :status="item.status" /></div></div>
        <div class="stat"><small>退款金额</small><div class="num">{{ formatMoney(Number(item.refundCents)) }}</div></div>
        <div class="stat"><small>申请数量</small><div class="num">{{ item.quantity }}</div></div>
        <div class="stat"><small>创建时间</small><div class="num" style="font-size:16px">{{ formatDate(item.createdAt) }}</div></div>
      </div>
    </section>
    <section class="panel">
      <h3>申请信息</h3>
      <p class="mt"><b>{{ item.productName || `订单行 #${item.lineId}` }}</b></p>
      <p>原因：{{ item.reason }}</p>
      <div v-if="item.evidenceRefs?.length" class="media-strip mt">
        <a v-for="url in item.evidenceRefs" :key="url" :href="url" target="_blank" rel="noopener">
          <img :src="url" alt="售后凭证" />
        </a>
      </div>
      <p class="muted">店铺 #{{ item.shopId }} · 订单行 #{{ item.lineId }} · 版本 {{ item.version }}</p>
    </section>
    <section class="panel">
      <h3>处理进度</h3>
      <div v-if="terminalRejected" class="note warn">本次售后申请已{{ item.status === 'CANCELLED' ? '取消' : '被拒绝' }}，退款未执行。</div>
      <div class="timeline mt">
        <div v-for="(step, index) in statusSteps" :key="step.key" :class="{ done: index <= currentIndex }">
          <b>{{ step.label }}</b>
          <div v-if="step.key === 'REQUESTED'" class="muted">{{ formatDate(item.createdAt) }}</div>
          <div v-if="step.key === 'REFUNDING' && currentIndex === 2" class="muted">已进行退款结算</div>
          <div v-if="step.key === 'SUCCEEDED' && currentIndex >= 3" class="muted">退款已到账</div>
        </div>
      </div>
      <p v-if="item.status === 'REFUND_UNKNOWN'" class="note">支付渠道结果尚未确认，平台正在核对退款结果，请稍后刷新。</p>
    </section>
  </template>
</template>

<style scoped>
.media-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.media-strip img {
  width: 88px;
  height: 88px;
  object-fit: cover;
  border-radius: 8px;
}
</style>

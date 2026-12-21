<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
import { api } from '../api'

const route = useRoute()
const orderId = computed(() => Number(route.params.orderId))
const tracking = ref<Record<string, any> | null>(null)
const loading = ref(true)
const error = ref<unknown>(null)

const stageLabels: Record<string, string> = {
  ORDER_CREATED: '订单已创建',
  PAYMENT_PENDING: '支付处理中',
  PAYMENT_SUCCEEDED: '支付成功',
  PAYMENT_FAILED: '支付未完成',
  FULFILLMENT_READY: '待履约',
  FULFILLMENT_EXECUTING: '履约处理中',
  FULFILLMENT_UNKNOWN: '履约结果待确认',
  FULFILLMENT_FAILED: '履约失败',
  FULFILLMENT_CANCELLED: '履约已取消',
  SHIPMENT_DISPATCHED: '包裹已发货',
  DELIVERY_CONFIRMED: '已确认收货',
}

function stageLabel(stage: string): string {
  return stageLabels[stage] ?? stage
}

async function load() {
  loading.value = true
  error.value = null
  try {
    tracking.value = (await api.orderTracking(orderId.value)) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
watch(orderId, load, { immediate: true })
</script>

<template>
  <div class="heading">
    <div><div class="cap">物流轨迹</div><h1>订单 #{{ orderId }}</h1></div>
    <router-link class="btn ghost" :to="`/orders/${orderId}`">返回订单详情</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!tracking?.lines?.length" title="暂无物流信息" hint="支付并发货后，这里会显示每个包裹的轨迹。" />
  <template v-else-if="tracking">
    <section class="metrics">
      <div class="grid" style="--n: 3">
        <div class="stat"><small>订单状态</small><div class="num"><StatusBadge :status="tracking.orderStatus" /></div></div>
        <div class="stat"><small>下单时间</small><div class="num" style="font-size:16px">{{ formatDate(tracking.orderCreatedAt) }}</div></div>
        <div class="stat"><small>包裹行数</small><div class="num">{{ tracking.lines.length }}</div></div>
      </div>
    </section>
    <section v-for="line in tracking.lines" :key="line.lineId" class="panel">
      <div class="row between">
        <h3>{{ line.productName || `订单行 #${line.lineId}` }} ×{{ line.quantity }}</h3>
        <StatusBadge :status="line.fulfilmentState" />
      </div>
      <p v-if="line.trackingRef" class="mt">物流单号：<b>{{ line.trackingRef }}</b></p>
      <div v-if="line.events?.length" class="timeline mt">
        <div v-for="(event, index) in line.events" :key="`${event.stage}-${index}`" :class="{ done: index === line.events.length - 1 }">
          <b>{{ stageLabel(String(event.stage)) }}</b>
          <div class="muted">{{ formatDate(event.occurredAt) }}<span v-if="event.detail"> · {{ event.detail }}</span></div>
        </div>
      </div>
      <p v-else class="muted mt">暂无轨迹节点。</p>
    </section>
  </template>
</template>

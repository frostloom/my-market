<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { operationId } from '../ids'

const route = useRoute()
const order = ref<Record<string, any> | null>(null)
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const payUrl = ref('')
const afterSale = ref<{ lineId: number; quantity: number; reason: string; evidenceRefs: string[] } | null>(null)
const review = ref<{ lineId: number; rating: number; text: string; images: string[] } | null>(null)
const lastAfterSaleId = ref<number | null>(null)
const orderId = computed(() => Number(route.params.orderId))

function fulfilmentLabel(state: unknown): string {
  const labels: Record<string, string> = {
    PENDING: '待履约',
    PENDING_SHIPMENT: '待发货',
    READY: '待履约',
    EXECUTING: '履约处理中',
    PROCESSING: '履约处理中',
    RESULT_UNKNOWN: '履约结果待确认',
    SHIPPED: '已发货',
    DELIVERED: '已送达',
    FULFILLED: '已履约',
    FAILED: '履约失败',
    CANCELLED: '已取消',
  }
  return labels[String(state ?? '')] ?? String(state ?? '待确认')
}

async function load() {
  loading.value = true
  error.value = null
  try {
    order.value = (await api.order(orderId.value)) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function run(task: () => Promise<void>) {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await task()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
function cancelOrder() {
  return run(async () => {
    order.value = (await api.cancelOrder(orderId.value)) as Record<string, any>
    message.value = '订单已取消'
  })
}
function pay() {
  return run(async () => {
    if (!order.value) return
    const started = (await api.beginPayment(orderId.value, {
      amountCents: Number(order.value.payableCents),
      quoteVersion: Number(order.value.quoteVersion),
      operationId: operationId('pay'),
    })) as Record<string, any>
    if (started.provider === 'mock') {
      await api.completeMockPayment(Number(started.tradeId))
      message.value = '模拟支付已完成'
      await load()
    } else if (started.payUrl) {
      payUrl.value = String(started.payUrl)
    } else {
      message.value = `支付已发起（${started.provider ?? '未配置渠道'}），请按渠道指引完成支付`
    }
  })
}
function deliver(lineId: number) {
  return run(async () => {
    await api.confirmDelivery(orderId.value, lineId, operationId('deliver'))
    message.value = '已确认收货'
    await load()
  })
}
async function uploadEvidence(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file || !afterSale.value) return
  busy.value = true
  error.value = null
  try {
    const uploaded = await api.uploadMedia(file)
    afterSale.value.evidenceRefs.push(uploaded.url)
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
    input.value = ''
  }
}
async function uploadReviewImage(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file || !review.value) return
  busy.value = true
  error.value = null
  try {
    const uploaded = await api.uploadMedia(file)
    review.value.images.push(uploaded.url)
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
    input.value = ''
  }
}
function submitAfterSale() {
  if (!afterSale.value) return
  return run(async () => {
    const created = (await api.applyAfterSale(afterSale.value!.lineId, {
      quantity: afterSale.value!.quantity,
      reason: afterSale.value!.reason,
      operationId: operationId('aftersale'),
      evidenceRefs: afterSale.value!.evidenceRefs,
    })) as Record<string, any>
    lastAfterSaleId.value = created.requestId ? Number(created.requestId) : null
    message.value = lastAfterSaleId.value ? `售后申请已提交（#${lastAfterSaleId.value}）` : '售后申请已提交'
    afterSale.value = null
    await load()
  })
}
function submitReview() {
  if (!review.value) return
  return run(async () => {
    await api.createReview(orderId.value, review.value!.lineId, {
      rating: review.value!.rating,
      text: review.value!.text,
      operationId: operationId('review'),
      images: review.value!.images,
    })
    message.value = '评价已提交'
    review.value = null
  })
}
watch(orderId, load)
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">订单详情</div><h1>订单 #{{ orderId }}</h1></div>
    <div class="row">
      <router-link class="btn ghost" :to="`/orders/${orderId}/track`">查看物流轨迹</router-link>
      <router-link class="btn ghost" to="/orders">返回订单列表</router-link>
    </div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }} <router-link v-if="lastAfterSaleId" :to="`/after-sales/${lastAfterSaleId}`">查看售后进度</router-link></p>
  <p v-if="payUrl" class="note">支付链接：<a :href="payUrl" class="text">{{ payUrl }}</a></p>
  <LoadingState v-if="loading" />
  <template v-else-if="order">
    <section class="metrics">
      <div class="grid" style="--n: 4">
        <div class="stat"><small>状态</small><div class="num"><StatusBadge :status="order.status" /></div></div>
        <div class="stat"><small>应付金额</small><div class="num">{{ formatMoney(Number(order.payableCents)) }}</div></div>
        <div class="stat"><small>报价版本</small><div class="num">{{ order.quoteVersion }}</div></div>
        <div class="stat"><small>下单时间</small><div class="num" style="font-size:16px">{{ formatDate(order.createdAt) }}</div></div>
      </div>
    </section>
    <section v-if="order.shippingAddress" class="panel">
      <h3>收货地址</h3>
      <p class="mt">
        {{ order.shippingAddress.recipient }} {{ order.shippingAddress.phone }} ·
        {{ order.shippingAddress.province }}{{ order.shippingAddress.city }}{{ order.shippingAddress.district }}{{ order.shippingAddress.detail }}
      </p>
    </section>
    <section class="panel">
      <div class="row between">
        <h3>订单行</h3>
        <div class="row">
          <button v-if="order.status === 'PENDING_PAYMENT'" class="btn" :disabled="busy" @click="pay">去支付</button>
          <button v-if="order.status === 'PENDING_PAYMENT'" class="btn ghost" :disabled="busy" @click="cancelOrder">取消订单</button>
        </div>
      </div>
      <div class="scroll mt">
        <table>
          <thead><tr><th>商品</th><th>数量</th><th>实付分摊</th><th>履约状态</th><th>操作</th></tr></thead>
          <tbody>
            <tr v-for="line in order.lines" :key="line.lineId">
              <td>{{ line.productName || `SKU ${line.skuId}` }}</td>
              <td>{{ line.quantity }}</td>
              <td>{{ formatMoney(Number(line.allocatedCents)) }}</td>
              <td><StatusBadge :status="line.fulfilmentState" :label="fulfilmentLabel(line.fulfilmentState)" /></td>
              <td>
                <div class="stack">
                  <small v-if="line.trackingRef || order.trackingRef">物流单号：{{ line.trackingRef || order.trackingRef }}</small>
                  <div class="row">
                    <router-link class="btn ghost" :to="`/orders/${orderId}/track`">查看物流</router-link>
                    <button v-if="line.fulfilmentState === 'SHIPPED'" class="btn ghost" :disabled="busy" @click="deliver(Number(line.lineId))">确认收货</button>
                    <button v-if="['PAID', 'PENDING_PAYMENT'].includes(String(order.status))" class="btn ghost" :disabled="busy" @click="afterSale = { lineId: Number(line.lineId), quantity: 1, reason: '', evidenceRefs: [] }">申请售后</button>
                    <button v-if="line.fulfilmentState === 'DELIVERED'" class="btn ghost" :disabled="busy" @click="review = { lineId: Number(line.lineId), rating: 5, text: '', images: [] }">写评价</button>
                  </div>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <section v-if="afterSale" class="panel">
      <h3>申请售后</h3>
      <div class="field-row mt">
        <label class="field"><span>数量</span><input v-model.number="afterSale.quantity" type="number" min="1" /></label>
        <label class="field"><span>原因</span><input v-model="afterSale.reason" /></label>
        <label class="field"><span>凭证图片</span><input type="file" accept="image/png,image/jpeg,image/webp,image/gif" :disabled="busy" @change="uploadEvidence" /></label>
        <button class="btn" :disabled="busy || !afterSale.reason" @click="submitAfterSale">提交申请</button>
      </div>
      <div v-if="afterSale.evidenceRefs.length" class="media-strip mt">
        <figure v-for="(url, index) in afterSale.evidenceRefs" :key="url">
          <img :src="url" alt="售后凭证" />
          <button class="btn ghost" type="button" @click="afterSale.evidenceRefs.splice(index, 1)">移除</button>
        </figure>
      </div>
    </section>
    <section v-if="review" class="panel">
      <h3>撰写评价</h3>
      <div class="field-row mt">
        <label class="field"><span>评分</span><input v-model.number="review.rating" type="number" min="1" max="5" /></label>
        <label class="field"><span>评价内容</span><input v-model="review.text" /></label>
        <label class="field"><span>评价图片</span><input type="file" accept="image/png,image/jpeg,image/webp,image/gif" :disabled="busy" @change="uploadReviewImage" /></label>
        <button class="btn" :disabled="busy" @click="submitReview">提交评价</button>
      </div>
      <div v-if="review.images.length" class="media-strip mt">
        <figure v-for="(url, index) in review.images" :key="url">
          <img :src="url" alt="评价图片" />
          <button class="btn ghost" type="button" @click="review.images.splice(index, 1)">移除</button>
        </figure>
      </div>
    </section>
  </template>
</template>

<style scoped>
.media-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}
.media-strip figure {
  margin: 0;
  display: grid;
  gap: 4px;
}
.media-strip img {
  width: 88px;
  height: 88px;
  object-fit: cover;
  border-radius: 8px;
  border: 1px solid var(--border, #e5e7eb);
}
</style>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
import { api } from '../api'

const campaigns = ref<Array<Record<string, any>>>([])
const reservations = ref<Array<Record<string, any>>>([])
const poison = ref<Array<Record<string, any>>>([])
const selected = ref<number | null>(null)
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const activityForm = ref({
  goodsId: 0,
  expectedSaleModeVersion: 0,
  seckillPriceCent: 100,
  quantity: 10,
  startAt: '',
  endAt: '',
})

function toLocalInput(date: Date): string {
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function resetActivityWindow() {
  const start = new Date(Date.now() + 60 * 60 * 1000)
  const end = new Date(start.getTime() + 60 * 60 * 1000)
  activityForm.value.startAt = toLocalInput(start)
  activityForm.value.endAt = toLocalInput(end)
}

async function createActivity() {
  const form = activityForm.value
  const startMs = new Date(form.startAt).getTime()
  const endMs = new Date(form.endAt).getTime()
  if (!form.goodsId || form.seckillPriceCent < 1 || form.quantity < 1 || !Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const created = (await api.createSeckillActivity({
      goods_id: Number(form.goodsId),
      expected_sale_mode_version: Number(form.expectedSaleModeVersion),
      seckill_price_cent: Number(form.seckillPriceCent),
      quantity: Number(form.quantity),
      start_at_ms: startMs,
      end_at_ms: endMs,
    })) as Record<string, any>
    message.value = `秒杀活动 #${created.activity_id ?? ''} 已创建（状态 ${created.promotion_state ?? 'preparing'}）`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}

async function load() {
  loading.value = true
  error.value = null
  try {
    const [campaignList, poisonList] = await Promise.all([api.seckillCampaigns(), api.seckillPoison()])
    campaigns.value = campaignList as Array<Record<string, any>>
    poison.value = poisonList as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function showReservations(allocationId: number) {
  selected.value = allocationId
  error.value = null
  try {
    reservations.value = (await api.seckillReservations(allocationId)) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  }
}
async function close(campaign: Record<string, any>) {
  if (!campaign.activityId) {
    error.value = new Error('该分配缺少活动 ID')
    return
  }
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.closeSeckillCampaign(Number(campaign.allocationId), Number(campaign.activityId))
    message.value = `活动 #${campaign.activityId} 已关闭`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
onMounted(() => {
  resetActivityWindow()
  return load()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>秒杀运营</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <h3>创建秒杀活动</h3>
      <p class="muted">向 mall-bff 管理端提交活动配置；销售版本取商品当前的 sale_mode_version。</p>
      <div class="field-row mt">
        <label class="field"><span>商品 ID</span><input v-model.number="activityForm.goodsId" type="number" min="1" /></label>
        <label class="field"><span>商品销售版本</span><input v-model.number="activityForm.expectedSaleModeVersion" type="number" min="0" /></label>
        <label class="field"><span>秒杀价（分）</span><input v-model.number="activityForm.seckillPriceCent" type="number" min="1" /></label>
        <label class="field"><span>分配库存</span><input v-model.number="activityForm.quantity" type="number" min="1" /></label>
        <label class="field"><span>开始时间</span><input v-model="activityForm.startAt" type="datetime-local" /></label>
        <label class="field"><span>结束时间</span><input v-model="activityForm.endAt" type="datetime-local" /></label>
        <button class="btn" type="button" :disabled="busy || !activityForm.goodsId" @click="createActivity">创建活动</button>
      </div>
    </section>
    <section class="panel">
      <h3>活动分配</h3>
      <EmptyState v-if="!campaigns.length" title="暂无秒杀分配" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>分配</th><th>活动</th><th>SKU</th><th>总量</th><th>占用</th><th>归还</th><th>可售</th><th>预留/释放</th><th>操作</th></tr></thead>
          <tbody>
            <tr v-for="campaign in campaigns" :key="campaign.allocationId">
              <td>#{{ campaign.allocationId }}</td>
              <td>{{ campaign.activityId ?? '-' }}</td>
              <td>#{{ campaign.skuId }}</td>
              <td>{{ campaign.quantity }}</td>
              <td>{{ campaign.held }}</td>
              <td>{{ campaign.returned }}</td>
              <td>{{ campaign.sellable }}</td>
              <td>{{ campaign.reservationCount }} / {{ campaign.releasedCount }}</td>
              <td>
                <div class="row">
                  <button class="btn ghost" @click="showReservations(Number(campaign.allocationId))">预留明细</button>
                  <button class="btn ghost" :disabled="busy" @click="close(campaign)">关闭活动</button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <section v-if="selected" class="panel">
      <h3>分配 #{{ selected }} 预留明细</h3>
      <EmptyState v-if="!reservations.length" title="暂无预留记录" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>订单</th><th>预留 ID</th><th>数量</th><th>秒杀价</th><th>原价</th><th>已释放</th><th>接受时间</th></tr></thead>
          <tbody>
            <tr v-for="reservation in reservations" :key="reservation.reservationId">
              <td>#{{ reservation.orderId }}</td>
              <td>{{ reservation.reservationId }}</td>
              <td>{{ reservation.quantity }}</td>
              <td>{{ reservation.seckillPriceCents }}</td>
              <td>{{ reservation.ordinaryPriceCents }}</td>
              <td><StatusBadge :status="reservation.released ? 'RELEASED' : 'HELD'" /></td>
              <td>{{ formatDate(reservation.acceptedAt) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <section class="panel">
      <h3>异常消息</h3>
      <EmptyState v-if="!poison.length" title="没有异常消息" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>ID</th><th>Topic</th><th>消息 ID</th><th>原因</th><th>时间</th></tr></thead>
          <tbody>
            <tr v-for="item in poison" :key="item.id">
              <td>#{{ item.id }}</td>
              <td>{{ item.topic }}</td>
              <td>{{ item.messageId }}</td>
              <td>{{ item.reason }}</td>
              <td>{{ formatDate(item.createdAt) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>

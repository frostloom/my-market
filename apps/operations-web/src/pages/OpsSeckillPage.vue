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
onMounted(load)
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

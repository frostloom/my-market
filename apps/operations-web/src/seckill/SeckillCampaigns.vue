<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import {
  closeCampaign,
  listCampaigns,
  listPoison,
  listReservations,
  type Campaign,
  type PoisonMessage,
  type Reservation,
} from './seckill'

/**
 * The platform's seckill campaign view.
 *
 * <p>Go runs the campaign; Trade owns the allocation and the orders it becomes.
 * This page is that half: what each allocation still has to sell, what became
 * an order, and which commands the consumer refused.
 *
 * <p>The reconciliation is shown as three counters rather than one number:
 * {@code quantity = held + returned + sellable}. An operator checking a stuck
 * campaign needs to see which of the three is wrong, not just that the total
 * does not add up.
 *
 * <p>Closing a campaign is the platform's decision. It moves unsold units back
 * to ordinary stock, and the page sends the activity the row showed, so the
 * server can refuse a close under the wrong campaign instead of returning stock
 * another campaign still needs.
 */
const props = defineProps<{ api: OperationsApi }>()

const campaigns = ref<Campaign[]>([])
const reservations = ref<Reservation[]>([])
const poison = ref<PoisonMessage[]>([])
const selected = ref<number | null>(null)
const activityFilter = ref('')
const error = ref('')
const notice = ref('')
const busy = ref(false)
/** Whether the campaign read has answered. An empty list is not "no campaigns" yet. */
const loaded = ref(false)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError ? failure.message : fallback
}

function yuan(cents: number): string {
  return (cents / 100).toFixed(2)
}

async function load() {
  error.value = ''
  const activity = activityFilter.value.trim()
  if (activity !== '' && !Number.isInteger(Number(activity))) {
    // A non-numeric filter would go to the server as `activityId=NaN`, which is
    // a 400 dressed up as "the campaign list failed". Refuse it here instead.
    error.value = '活动编号必须是数字'
    return
  }
  busy.value = true
  try {
    campaigns.value = await listCampaigns(
      props.api,
      activity === '' ? null : Number(activity),
    )
    loaded.value = true
  } catch (failure) {
    campaigns.value = []
    loaded.value = false
    error.value = message(failure, '秒杀活动加载失败')
  } finally {
    busy.value = false
  }
}

async function loadPoison() {
  try {
    poison.value = await listPoison(props.api)
  } catch (failure) {
    poison.value = []
    error.value = message(failure, '异常消息加载失败')
  }
}

async function select(campaign: Campaign) {
  error.value = ''
  selected.value = campaign.allocationId
  try {
    reservations.value = await listReservations(props.api, campaign.allocationId)
  } catch (failure) {
    reservations.value = []
    error.value = message(failure, '预约记录加载失败')
  }
}

async function close(campaign: Campaign) {
  error.value = ''
  notice.value = ''
  if (campaign.activityId == null) {
    error.value = '该分配尚未绑定活动，无法结束'
    return
  }
  busy.value = true
  try {
    const result = await closeCampaign(props.api, campaign.allocationId, campaign.activityId)
    notice.value = `活动 ${result.activityId} 已结束，${result.returnedQuantity} 件退回普通库存`
    await load()
    if (selected.value === campaign.allocationId) {
      reservations.value = await listReservations(props.api, campaign.allocationId)
    }
  } catch (failure) {
    error.value = message(failure, '结束活动失败')
  } finally {
    busy.value = false
  }
}

onMounted(async () => {
  await load()
  await loadPoison()
})
</script>

<template>
  <main class="seckill">
    <h1>秒杀运营</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <section>
      <h2>活动分配</h2>
      <label>
        活动编号
        <input v-model="activityFilter" data-test="activity-filter" inputmode="numeric" />
      </label>
      <button type="button" data-test="refresh" :disabled="busy" @click="load">刷新</button>

      <p v-if="loaded && campaigns.length === 0 && !busy" data-test="no-campaigns">
        暂无进行中的秒杀活动
      </p>

      <ul>
        <li v-for="campaign in campaigns" :key="campaign.allocationId" :data-test="`campaign-${campaign.allocationId}`">
          <span data-test="campaign-activity">活动 {{ campaign.activityId }}</span>
          <span data-test="campaign-sku">SKU {{ campaign.skuId }}</span>
          <span data-test="campaign-quantity">总量 {{ campaign.quantity }}</span>
          <span data-test="campaign-held">占用 {{ campaign.held }}</span>
          <span data-test="campaign-returned">退回 {{ campaign.returned }}</span>
          <span :data-test="`sellable-${campaign.allocationId}`">可售 {{ campaign.sellable }}</span>
          <span data-test="campaign-reservations">订单 {{ campaign.reservationCount }}</span>
          <button
            type="button"
            :data-test="`reservations-${campaign.allocationId}`"
            :disabled="busy"
            @click="select(campaign)"
          >
            预约记录
          </button>
          <button
            type="button"
            :data-test="`close-${campaign.allocationId}`"
            :disabled="busy || campaign.activityId == null"
            @click="close(campaign)"
          >
            结束活动
          </button>
        </li>
      </ul>
    </section>

    <section v-if="selected !== null" data-test="reservation-list">
      <h2>预约记录</h2>
      <ul>
        <li v-for="row in reservations" :key="row.orderId" :data-test="`reservation-${row.orderId}`">
          <span data-test="reservation-id">{{ row.reservationId }}</span>
          <span data-test="reservation-quantity">×{{ row.quantity }}</span>
          <span data-test="reservation-price">¥{{ yuan(row.seckillPriceCents) }}</span>
          <span data-test="reservation-released">{{ row.released ? '已释放' : '持有中' }}</span>
        </li>
      </ul>
    </section>

    <section>
      <h2>异常消息</h2>
      <p v-if="poison.length === 0" data-test="no-poison">没有无法处理的消息</p>
      <ul>
        <li v-for="row in poison" :key="row.id" :data-test="`poison-${row.id}`">
          <span data-test="poison-message">{{ row.messageId }}</span>
          <span data-test="poison-reason">{{ row.reason }}</span>
        </li>
      </ul>
    </section>
  </main>
</template>

<style scoped>
.seckill {
  max-width: 60rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

label {
  display: inline-grid;
  gap: 0.25rem;
  margin-right: 0.75rem;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}
</style>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { money, timestamp, describeFailure } from '../shared/format'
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
 * <p>The reconciliation is shown as a small bar plus its four numbers:
 * {@code quantity = held + returned + sellable}. An operator checking a stuck
 * campaign needs to see which part is wrong, and a bar makes a campaign that is
 * nearly sold out obvious before any number is read.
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
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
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
    campaigns.value = await listCampaigns(props.api, activity === '' ? null : Number(activity))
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

/** A share of the allocation, as a width; a zero allocation has no bar. */
function share(part: number, total: number): string {
  if (total <= 0) {
    return '0%'
  }
  return `${Math.max(0, Math.min(100, (part / total) * 100))}%`
}

onMounted(async () => {
  await load()
  await loadPoison()
})
</script>

<template>
  <div class="seckill">
    <Feedback :error="error" :notice="notice" />

    <div class="toolbar">
      <label class="field">
        活动编号
        <input v-model="activityFilter" data-test="activity-filter" inputmode="numeric" placeholder="全部活动" />
      </label>
      <button type="button" class="btn-quiet" data-test="refresh" :disabled="busy" @click="load">
        刷新
      </button>
    </div>

    <section class="section">
      <div class="section__head">
        <h2>活动分配</h2>
        <span class="legend">
          <span class="legend__key"><span class="legend__dot legend__dot--held" />占用</span>
          <span class="legend__key"><span class="legend__dot legend__dot--returned" />退回</span>
          <span class="legend__key"><span class="legend__dot legend__dot--sellable" />可售</span>
          <span class="section__hint">总量 = 占用 + 退回 + 可售</span>
        </span>
      </div>

      <p v-if="loaded && campaigns.length === 0 && !busy" class="empty" data-test="no-campaigns">
        暂无进行中的秒杀活动
        <span class="empty__hint">活动由 Go 侧创建并绑定分配后才会出现。</span>
      </p>

      <div v-else-if="campaigns.length > 0" class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>活动</th>
              <th>SKU</th>
              <th>库存</th>
              <th class="is-num">总量</th>
              <th class="is-num">占用</th>
              <th class="is-num">退回</th>
              <th class="is-num">可售</th>
              <th class="is-num">订单</th>
              <th class="is-actions">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="campaign in campaigns"
              :key="campaign.allocationId"
              :data-test="`campaign-${campaign.allocationId}`"
            >
              <td class="num" data-test="campaign-activity">{{ campaign.activityId }}</td>
              <td class="num" data-test="campaign-sku">{{ campaign.skuId }}</td>
              <td class="stock">
                <div class="bar" role="img" :aria-label="`可售 ${campaign.sellable} / 总量 ${campaign.quantity}`">
                  <span class="bar__part bar__part--held" :style="{ width: share(campaign.held, campaign.quantity) }" />
                  <span class="bar__part bar__part--returned" :style="{ width: share(campaign.returned, campaign.quantity) }" />
                  <span class="bar__part bar__part--sellable" :style="{ width: share(campaign.sellable, campaign.quantity) }" />
                </div>
              </td>
              <td class="is-num" data-test="campaign-quantity">{{ campaign.quantity }}</td>
              <td class="is-num" data-test="campaign-held">{{ campaign.held }}</td>
              <td class="is-num" data-test="campaign-returned">{{ campaign.returned }}</td>
              <td class="is-num strong" :data-test="`sellable-${campaign.allocationId}`">
                {{ campaign.sellable }}
              </td>
              <td class="is-num is-muted" data-test="campaign-reservations">
                {{ campaign.reservationCount }}
              </td>
              <td class="is-actions">
                <button
                  type="button"
                  class="btn-quiet"
                  :data-test="`reservations-${campaign.allocationId}`"
                  :disabled="busy"
                  @click="select(campaign)"
                >
                  预约记录
                </button>
                <button
                  type="button"
                  class="btn-primary"
                  :data-test="`close-${campaign.allocationId}`"
                  :disabled="busy || campaign.activityId == null"
                  @click="close(campaign)"
                >
                  结束活动
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section v-if="selected !== null" class="section" data-test="reservation-list">
      <div class="section__head">
        <h2>预约记录</h2>
        <span class="section__hint">分配 {{ selected }} · 最新在前</span>
      </div>
      <p v-if="reservations.length === 0" class="empty">这个分配还没有产生预约。</p>
      <div v-else class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>预约</th>
              <th class="is-num">数量</th>
              <th class="is-num">秒杀价</th>
              <th class="is-num">原价</th>
              <th>状态</th>
              <th>接受时间</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="row in reservations" :key="row.orderId" :data-test="`reservation-${row.orderId}`">
              <td class="num" data-test="reservation-id">{{ row.reservationId }}</td>
              <td class="is-num" data-test="reservation-quantity">{{ row.quantity }}</td>
              <td class="is-num" data-test="reservation-price">¥{{ money(row.seckillPriceCents) }}</td>
              <td class="is-num is-muted">¥{{ money(row.ordinaryPriceCents) }}</td>
              <td data-test="reservation-released">
                <StatusPill
                  :label="row.released ? '已释放' : '持有中'"
                  :tone="row.released ? 'slate' : 'pine'"
                />
              </td>
              <td class="num is-muted">{{ timestamp(row.acceptedAt) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>异常消息</h2>
        <span class="section__hint">消费者拒绝处理的消息，只保留标识、摘要和原因</span>
      </div>
      <p v-if="poison.length === 0" class="empty" data-test="no-poison">没有无法处理的消息</p>
      <div v-else class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>消息</th>
              <th>事件</th>
              <th>原因</th>
              <th>时间</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="row in poison" :key="row.id" :data-test="`poison-${row.id}`">
              <td class="num" data-test="poison-message">{{ row.messageId }}</td>
              <td class="num is-muted">{{ row.eventId ?? '—' }}</td>
              <td class="is-wrap" data-test="poison-reason">{{ row.reason }}</td>
              <td class="num is-muted">{{ timestamp(row.createdAt) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

<style scoped>
.seckill {
  max-width: 80rem;
}

.strong {
  font-weight: 600;
}

.stock {
  width: 7rem;
  min-width: 6rem;
}

.bar {
  display: flex;
  height: 6px;
  overflow: hidden;
  border-radius: 3px;
  background: var(--surface-2);
}

.bar__part {
  height: 100%;
}

.bar__part--held {
  background: var(--seal);
}

.bar__part--returned {
  background: var(--rule-strong);
}

.bar__part--sellable {
  background: var(--pine);
}

.legend {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.6rem;
  color: var(--ink-3);
  font-size: 11px;
}

.legend__key {
  display: inline-flex;
  align-items: center;
  gap: 0.25rem;
}

.legend .section__hint {
  margin-left: 0.4rem;
}

.legend__dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
}

.legend__dot--held {
  background: var(--seal);
}

.legend__dot--returned {
  background: var(--rule-strong);
}

.legend__dot--sellable {
  background: var(--pine);
}
</style>

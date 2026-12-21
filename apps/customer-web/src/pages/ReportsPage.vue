<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
import { api } from '../api'
import { operationId } from '../ids'

const route = useRoute()
const items = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const timelines = ref<Record<number, Array<Record<string, any>>>>({})
const openTimeline = ref<number | null>(null)
const appealDrafts = ref<Record<number, string>>({})
const form = ref({
  targetType: 'REVIEW',
  targetId: 0,
  shopId: 0,
  contentVersion: 1,
  reason: '',
})

function statusLabel(status: string): string {
  const labels: Record<string, string> = {
    submitted: '已提交',
    in_review: '处理中',
    actioned: '已处理',
    rejected: '已驳回',
    appealed: '申诉中',
    closed: '已关闭',
  }
  return labels[status] ?? status
}

function applyQuery() {
  const targetType = typeof route.query.targetType === 'string'
    ? route.query.targetType
    : typeof route.query.target_type === 'string'
      ? route.query.target_type
      : ''
  if (targetType === 'REVIEW' || targetType === 'MESSAGE') form.value.targetType = targetType
  const targetId = Number(route.query.targetId ?? route.query.target_id ?? 0)
  if (targetId > 0) form.value.targetId = targetId
  const shopId = Number(route.query.shopId ?? route.query.shop_id ?? 0)
  if (shopId > 0) form.value.shopId = shopId
  const contentVersion = Number(route.query.contentVersion ?? route.query.content_version ?? 0)
  if (contentVersion > 0) form.value.contentVersion = contentVersion
  else if (form.value.targetType === 'MESSAGE') form.value.contentVersion = 1
}

async function load() {
  loading.value = true
  error.value = null
  try {
    items.value = (await api.reports()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function submit() {
  if (!form.value.targetId || !form.value.shopId || !form.value.reason.trim()) {
    error.value = new Error('请填写被举报内容 ID、店铺 ID 和举报原因')
    return
  }
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.submitReport({
      targetType: form.value.targetType,
      targetId: Number(form.value.targetId),
      shopId: Number(form.value.shopId),
      reason: form.value.reason.trim(),
      contentVersion: Number(form.value.contentVersion || 1),
      operationId: operationId('report'),
    })
    form.value = { ...form.value, targetId: 0, reason: '' }
    message.value = '举报已提交，可在下方查看处理进度'
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function toggleTimeline(reportId: number) {
  if (openTimeline.value === reportId) {
    openTimeline.value = null
    return
  }
  openTimeline.value = reportId
  if (timelines.value[reportId]) return
  try {
    timelines.value[reportId] = (await api.reportTimeline(reportId)) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  }
}
async function appeal(report: Record<string, any>) {
  const id = Number(report.reportId)
  const detail = (appealDrafts.value[id] ?? '').trim()
  if (!detail) {
    error.value = new Error('请填写申诉说明')
    return
  }
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.appealReport(id, { detail })
    appealDrafts.value[id] = ''
    delete timelines.value[id]
    message.value = `举报 #${id} 已提交申诉`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
watch(() => form.value.targetType, (type) => {
  if (type === 'MESSAGE') form.value.contentVersion = 1
})
watch(() => route.query, applyQuery)
onMounted(async () => {
  applyQuery()
  await load()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">个人中心</div><h1>我的举报</h1></div>
    <router-link class="btn ghost" to="/messages">前往消息</router-link>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>

  <section class="panel">
    <h3>提交举报</h3>
    <div class="field-row mt">
      <label class="field">
        <span>举报对象类型</span>
        <select v-model="form.targetType">
          <option value="REVIEW">商品评价</option>
          <option value="MESSAGE">会话消息</option>
        </select>
      </label>
      <label class="field"><span>评价/消息 ID</span><input v-model.number="form.targetId" type="number" min="1" class="input" /></label>
      <label class="field"><span>店铺 ID</span><input v-model.number="form.shopId" type="number" min="1" class="input" /></label>
      <label class="field"><span>内容版本</span><input v-model.number="form.contentVersion" type="number" min="1" class="input" /></label>
      <label class="field"><span>举报原因</span><input v-model="form.reason" class="input" placeholder="请描述问题" /></label>
      <button class="btn" type="button" :disabled="busy" @click="submit">提交举报</button>
    </div>
    <p class="note">可在商品详情页的评价或消息会话的消息旁点击“举报”自动带入内容信息。</p>
  </section>

  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="还没有举报记录" hint="提交举报后会在这里展示处理进度。" />
  <div v-else class="stack">
    <article v-for="item in items" :key="item.reportId" class="panel">
      <div class="row between">
        <b>举报 #{{ item.reportId }} · {{ item.targetType }} #{{ item.targetId }}</b>
        <StatusBadge :status="item.status" :label="statusLabel(String(item.status))" />
      </div>
      <p>{{ item.reason }}</p>
      <p class="muted">店铺 #{{ item.shopId }} · 证据 {{ item.evidenceRef }}</p>
      <div class="row">
        <button class="btn ghost" type="button" @click="toggleTimeline(Number(item.reportId))">
          {{ openTimeline === Number(item.reportId) ? '收起进度' : '查看处理进度' }}
        </button>
      </div>
      <div v-if="openTimeline === Number(item.reportId)" class="stack mt">
        <EmptyState v-if="!(timelines[Number(item.reportId)] || []).length" title="暂无处理记录" />
        <div v-else class="timeline">
          <div v-for="(entry, index) in timelines[Number(item.reportId)]" :key="index">
            <b>{{ entry.action }}</b>
            <div class="muted">{{ entry.actor }} · {{ entry.detail || '-' }}</div>
          </div>
        </div>
      </div>
      <div v-if="['actioned', 'rejected'].includes(String(item.status))" class="field-row mt">
        <label class="field"><span>申诉说明</span><input v-model="appealDrafts[Number(item.reportId)]" class="input" placeholder="填写申诉理由" /></label>
        <button class="btn" type="button" :disabled="busy" @click="appeal(item)">提交申诉</button>
      </div>
    </article>
  </div>
</template>

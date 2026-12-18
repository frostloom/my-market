<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'

const items = ref<Array<Record<string, any>>>([])
const timeline = ref<Array<Record<string, any>>>([])
const timelineId = ref<number | null>(null)
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const details = ref<Record<number, string>>({})
const evidence = ref<Record<string, any> | null>(null)

async function load() {
  loading.value = true
  error.value = null
  try {
    items.value = (await api.reportQueue()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function act(item: Record<string, any>, action: 'claim' | 'action' | 'reject' | 'close') {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const id = Number(item.reportId)
    if (action === 'claim') await api.claimReport(id)
    else if (action === 'action') await api.actReport(id, { detail: details.value[id] ?? '' })
    else if (action === 'reject') await api.rejectReport(id, { detail: details.value[id] ?? '' })
    else await api.closeReport(id)
    message.value = `举报 #${id} 已更新`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function showTimeline(id: number) {
  error.value = null
  try {
    timelineId.value = id
    timeline.value = (await api.reportTimeline(id)) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  }
}
async function showEvidence(id: number) {
  error.value = null
  try {
    evidence.value = (await api.reportEvidence(id)) as Record<string, any>
  } catch (caught) {
    error.value = caught
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>举报治理</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="没有待处理举报" />
  <div v-else class="stack">
    <article v-for="item in items" :key="item.reportId" class="panel">
      <div class="row between">
        <b>举报 #{{ item.reportId }} · {{ item.targetType }} #{{ item.targetId }}</b>
        <StatusBadge :status="item.status" />
      </div>
      <p>原因：{{ item.reason }} · 店铺 {{ item.shopId }} · 证据 {{ item.evidenceRef }}</p>
      <div class="field-row">
        <label class="field"><span>处理说明</span><input v-model="details[Number(item.reportId)]" /></label>
        <div class="row">
          <button class="btn ghost" :disabled="busy || item.status !== 'SUBMITTED'" @click="act(item, 'claim')">领取</button>
          <button class="btn ghost" :disabled="busy" @click="act(item, 'action')">处置</button>
          <button class="btn ghost" :disabled="busy" @click="act(item, 'reject')">驳回</button>
          <button class="btn ghost" :disabled="busy" @click="act(item, 'close')">关闭</button>
          <button class="btn ghost" @click="showTimeline(Number(item.reportId))">时间线</button>
          <button class="btn ghost" @click="showEvidence(Number(item.reportId))">查看证据</button>
        </div>
      </div>
    </article>
  </div>
  <section v-if="evidence" class="panel mt">
    <h3>举报 #{{ evidence.reportId }} 证据 · {{ evidence.evidenceRef }}</h3>
    <p>{{ evidence.content }}</p>
    <small v-for="(value, key) in evidence.attributes" :key="key" class="note">{{ key }}: {{ value }}</small>
  </section>
  <section v-if="timelineId" class="panel mt">
    <h3>举报 #{{ timelineId }} 时间线</h3>
    <div class="timeline mt">
      <div v-for="(entry, index) in timeline" :key="index">
        <b>{{ entry.action }}</b> · {{ entry.actor }}
        <p>{{ entry.detail }}</p>
      </div>
    </div>
  </section>
</template>

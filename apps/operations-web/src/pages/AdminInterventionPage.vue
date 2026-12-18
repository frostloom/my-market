<script setup lang="ts">
import { ref } from 'vue'
import { ErrorNotice, StatusBadge } from '@my-market/web-ui'
import type { Json } from '@my-market/web-api-client'
import { api } from '../api'

const form = ref({ session_id: '', action_id: '', decision: 'terminate', tenant_id: 1 })
const events = ref<Json[]>([])
const result = ref<Json | null>(null)
const loading = ref(false)
const error = ref<unknown>(null)

async function submit() {
  loading.value = true
  error.value = null
  result.value = null
  try {
    result.value = (await api.adminPost('/actions', {
      session_id: form.value.session_id,
      action_id: form.value.action_id,
      decision: form.value.decision,
      tenant_id: Number(form.value.tenant_id),
    })) as Json
    await loadEvents()
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}

async function loadEvents() {
  if (!form.value.action_id.trim()) {
    events.value = []
    return
  }
  try {
    const page = await api.adminGet<Json>('/agent-events', { action_id: form.value.action_id })
    events.value = Array.isArray(page.items) ? (page.items as Json[]) : []
  } catch (caught) {
    error.value = caught
  }
}
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>动作人工干预</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <section class="panel">
    <p class="note">按会话与动作 ID 终止待确认动作、重试可重试失败动作，或尝试补偿；每次干预都会写入动作事件台账。</p>
    <form class="stack" @submit.prevent="submit">
      <div class="row">
        <label class="field"><span>会话 ID</span><input v-model="form.session_id" class="input" required /></label>
        <label class="field"><span>动作 ID</span><input v-model="form.action_id" class="input" required /></label>
        <label class="field"><span>目标租户</span><input v-model.number="form.tenant_id" class="input" type="number" min="1" /></label>
        <label class="field">
          <span>干预动作</span>
          <select v-model="form.decision">
            <option value="terminate">终止（terminate）</option>
            <option value="retry">重试（retry）</option>
            <option value="compensate">补偿（compensate）</option>
          </select>
        </label>
      </div>
      <div class="row">
        <button class="btn" type="submit" :disabled="loading">{{ loading ? '处理中…' : '提交干预' }}</button>
        <button class="btn ghost" type="button" @click="loadEvents">加载事件台账</button>
      </div>
    </form>
  </section>
  <section v-if="result" class="panel">
    <h2>干预结果</h2>
    <pre class="code">{{ JSON.stringify(result, null, 2) }}</pre>
  </section>
  <section class="panel">
    <div class="row between">
      <h2>动作事件</h2>
      <StatusBadge :tone="events.length ? 'info' : 'neutral'">{{ events.length }} 条</StatusBadge>
    </div>
    <pre v-if="!events.length" class="note">按动作 ID 查询后展示事件记录。</pre>
    <pre v-else class="code">{{ JSON.stringify(events, null, 2) }}</pre>
  </section>
</template>

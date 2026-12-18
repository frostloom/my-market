<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ErrorNotice, LoadingState } from '@my-market/web-ui'
import type { Json } from '@my-market/web-api-client'
import { api } from '../api'

interface TaskMetric {
  source: string
  agent_id: string
  skill: string
  state: string
  count: number
  avg_duration_ms: number
}
interface EventMetric {
  event_type: string
  count: number
}

const since = ref('')
const until = ref('')
const source = ref('')
const workspaceId = ref('')
const loading = ref(false)
const error = ref<unknown>(null)
const tasks = ref<TaskMetric[]>([])
const events = ref<EventMetric[]>([])

const totalTasks = computed(() => tasks.value.reduce((sum, row) => sum + row.count, 0))
const completedTasks = computed(() =>
  tasks.value.filter((row) => row.state === 'completed').reduce((sum, row) => sum + row.count, 0),
)
const failedTasks = computed(() =>
  tasks.value.filter((row) => row.state === 'failed').reduce((sum, row) => sum + row.count, 0),
)
const successRate = computed(() =>
  totalTasks.value ? `${((completedTasks.value / totalTasks.value) * 100).toFixed(1)}%` : '—',
)
const eventTotal = computed(() => events.value.reduce((sum, row) => sum + row.count, 0))

async function load() {
  loading.value = true
  error.value = null
  try {
    const query: Record<string, string | number> = {}
    if (since.value) query.since = new Date(since.value).toISOString()
    if (until.value) query.until = new Date(until.value).toISOString()
    if (source.value) query.source = source.value
    if (workspaceId.value) query.workspace_id = Number(workspaceId.value)
    const data = (await api.adminGet<Json>('/agent-metrics', query)) as {
      tasks?: TaskMetric[]
      events?: EventMetric[]
    }
    tasks.value = data.tasks ?? []
    events.value = data.events ?? []
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="heading">
    <div>
      <div class="cap">AI 管理</div>
      <h1>灰度对比指标</h1>
    </div>
    <button class="btn ghost" type="button" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <section class="panel">
    <form class="row" @submit.prevent="load">
      <label class="field"><span>起始时间</span><input v-model="since" type="datetime-local" /></label>
      <label class="field"><span>结束时间</span><input v-model="until" type="datetime-local" /></label>
      <label class="field">
        <span>路径来源</span>
        <select v-model="source">
          <option value="">全部</option>
          <option value="browser">browser（A2A 远程）</option>
          <option value="agent_admin">agent_admin</option>
        </select>
      </label>
      <label class="field"><span>工作区 ID</span><input v-model="workspaceId" inputmode="numeric" /></label>
      <button class="btn" type="submit" :disabled="loading">查询</button>
    </form>
  </section>
  <div class="stats">
    <div class="stat"><span>任务总数</span><b>{{ totalTasks }}</b></div>
    <div class="stat"><span>成功任务</span><b>{{ completedTasks }}</b></div>
    <div class="stat"><span>成功率</span><b>{{ successRate }}</b></div>
    <div class="stat"><span>失败任务</span><b>{{ failedTasks }}</b></div>
    <div class="stat"><span>动作事件</span><b>{{ eventTotal }}</b></div>
  </div>
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <h2>任务分布</h2>
      <div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>来源</th><th>子 Agent</th><th>技能</th><th>状态</th><th>数量</th><th>平均耗时(ms)</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(row, index) in tasks" :key="index">
              <td>{{ row.source || '—' }}</td>
              <td>{{ row.agent_id || '—' }}</td>
              <td>{{ row.skill || '—' }}</td>
              <td>{{ row.state }}</td>
              <td>{{ row.count }}</td>
              <td>{{ Number(row.avg_duration_ms).toFixed(1) }}</td>
            </tr>
            <tr v-if="!tasks.length"><td colspan="6" class="muted">当前窗口暂无任务记录。</td></tr>
          </tbody>
        </table>
      </div>
    </section>
    <section class="panel">
      <h2>动作事件分布</h2>
      <div class="table-wrap">
        <table>
          <thead><tr><th>事件类型</th><th>数量</th></tr></thead>
          <tbody>
            <tr v-for="row in events" :key="row.event_type">
              <td>{{ row.event_type }}</td>
              <td>{{ row.count }}</td>
            </tr>
            <tr v-if="!events.length"><td colspan="2" class="muted">当前窗口暂无动作事件。</td></tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>

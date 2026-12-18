<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const workspaces = ref<Array<Record<string, any>>>([])
const models = ref<Array<Record<string, any>>>([])
const plans = ref<Array<Record<string, any>>>([])
const selected = ref<Record<string, any> | null>(null)
const overview = ref<Record<string, any> | null>(null)
const members = ref<Array<Record<string, any>>>([])
const keys = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)
const newName = ref('')
const createdKey = ref('')

async function load() {
  loading.value = true
  error.value = null
  try {
    const [workspaceList, modelList, planList] = await Promise.all([
      api.workspaces().catch(() => []),
      api.models().catch(() => []),
      api.plans().catch(() => []),
    ])
    workspaces.value = workspaceList as Array<Record<string, any>>
    models.value = modelList as Array<Record<string, any>>
    plans.value = planList as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function inspect(workspace: Record<string, any>) {
  selected.value = workspace
  error.value = null
  const id = Number(workspace.workspace_id ?? workspace.id)
  try {
    const [overviewData, memberList, keyList] = await Promise.all([
      api.workspaceOverview(id).catch(() => ({})),
      api.workspaceMembers(id).catch(() => []),
      api.workspaceKeys(id).catch(() => []),
    ])
    const data = overviewData as Record<string, any>
    overview.value = (data.overview as Record<string, any>) ?? data
    members.value = memberList as Array<Record<string, any>>
    keys.value = keyList as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  }
}
async function createWorkspace() {
  if (!newName.value.trim()) return
  error.value = null
  try {
    await api.createWorkspace({ name: newName.value.trim() })
    newName.value = ''
    await load()
  } catch (caught) {
    error.value = caught
  }
}
async function createKey() {
  if (!selected.value) return
  error.value = null
  try {
    const key = (await api.createWorkspaceKey(Number(selected.value.workspace_id ?? selected.value.id), { name: 'frontend' })) as Record<string, any>
    createdKey.value = String(key.key ?? key.api_key ?? key.secret ?? '已创建')
    await inspect(selected.value)
  } catch (caught) {
    error.value = caught
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 工作台</div><h1>工作空间与用量</h1></div>
    <router-link class="btn ghost" to="/assistant">打开 AI 客服</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <div class="row between">
        <h3>我的工作空间</h3>
        <div class="row">
          <input v-model="newName" placeholder="新工作空间名称" />
          <button class="btn" :disabled="!newName.trim()" @click="createWorkspace">创建</button>
        </div>
      </div>
      <EmptyState v-if="!workspaces.length" title="还没有 AI 工作空间" hint="创建后可管理成员、API Key 并查看用量。" />
      <div v-else class="grid mt" style="--n: 3">
        <button v-for="ws in workspaces" :key="ws.workspace_id ?? ws.id" class="panel" style="margin:0;text-align:left" @click="inspect(ws)">
          <b>{{ ws.name ?? ws.workspace_name ?? `工作空间 ${ws.id}` }}</b>
          <small>ID {{ ws.workspace_id ?? ws.id }} · {{ ws.type ?? ws.workspace_type ?? 'PERSONAL' }}</small>
        </button>
      </div>
    </section>
    <section v-if="selected" class="panel">
      <div class="row between">
        <h3>{{ selected.name ?? selected.workspace_name ?? `工作空间 ${selected.workspace_id ?? selected.id}` }}</h3>
        <button class="btn ghost" @click="createKey">创建 API Key</button>
      </div>
      <p v-if="createdKey" class="note">新 API Key（只显示一次）：<code>{{ createdKey }}</code></p>
      <div v-if="overview?.balance_cent !== undefined" class="metrics">
        <div class="grid" style="--n: 2">
          <div class="stat"><small>余额</small><div class="num">{{ formatMoney(Number(overview.balance_cent)) }}</div></div>
          <div class="stat"><small>更新时间</small><div class="num" style="font-size:16px">{{ formatDate(overview.updated_at) }}</div></div>
        </div>
      </div>
      <h3 class="mt">成员</h3>
      <div class="scroll mt">
        <table>
          <thead><tr><th>主体</th><th>角色</th></tr></thead>
          <tbody>
            <tr v-for="member in members" :key="member.subject_id ?? member.subjectId">
              <td>{{ member.subject_id ?? member.subjectId }}</td>
              <td>{{ member.role }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <h3 class="mt">API Key</h3>
      <div class="scroll mt">
        <table>
          <thead><tr><th>ID</th><th>名称</th><th>状态</th></tr></thead>
          <tbody>
            <tr v-for="key in keys" :key="key.id">
              <td>#{{ key.id }}</td>
              <td>{{ key.name }}</td>
              <td>{{ key.status }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <section class="panel">
      <h3>模型与套餐</h3>
      <div class="grid mt" style="--n: 2">
        <div>
          <h4>模型目录</h4>
          <EmptyState v-if="!models.length" title="暂无模型" />
          <ul v-else>
            <li v-for="model in models" :key="model.model_id ?? model.id ?? model.name">{{ model.display_name ?? model.name ?? model.model_id }}</li>
          </ul>
        </div>
        <div>
          <h4>套餐目录</h4>
          <EmptyState v-if="!plans.length" title="暂无套餐" />
          <ul v-else>
            <li v-for="plan in plans" :key="plan.id ?? plan.plan_id">{{ plan.name ?? plan.title }} · {{ formatMoney(Number(plan.price_cent ?? plan.priceCents ?? 0)) }}</li>
          </ul>
        </div>
      </div>
    </section>
  </template>
</template>

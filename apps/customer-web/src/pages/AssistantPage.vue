<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import type { ChatResponse, PendingAction } from '@my-market/web-api-client'
import { ErrorNotice, StatusBadge, formatDate } from '@my-market/web-ui'
import { api, apiClient } from '../api'

interface Message {
  role: 'user' | 'assistant'
  text: string
  pending?: PendingAction[]
}

const SESSION_KEY = 'my-market.assistant.session'
const messages = ref<Message[]>([])
const sessionId = ref(localStorage.getItem(SESSION_KEY) ?? '')
const input = ref('')
const sent = ref('')
const busy = ref(false)
const error = ref<unknown>(null)
const stream = ref(true)
const workspaces = ref<Array<Record<string, any>>>([])
const workspaceId = ref<number | undefined>(undefined)
const acknowledged = ref<Record<string, boolean>>({})
const pendingActions = ref<PendingAction[]>([])
const tasks = ref<Array<Record<string, any>>>([])

const endpoint = computed(() =>
  workspaceId.value ? `/api/ai/workspaces/${workspaceId.value}/chat` : '/api/ai/assistant/chat',
)

function remember(response: ChatResponse) {
  if (response.session_id) {
    sessionId.value = response.session_id
    localStorage.setItem(SESSION_KEY, response.session_id)
  }
  pendingActions.value = response.pending_actions?.length
    ? response.pending_actions
    : response.pending_action
      ? [response.pending_action]
      : []
  if (Array.isArray(response.tasks)) tasks.value = response.tasks
}

function mergeTask(task: Record<string, any>) {
  if (!task || typeof task.task_id !== 'string') return
  const index = tasks.value.findIndex((item) => item.task_id === task.task_id)
  if (index >= 0) tasks.value.splice(index, 1, task)
  else tasks.value.push(task)
}

async function send() {
  const text = input.value.trim()
  if (!text || busy.value) return
  error.value = null
  messages.value.push({ role: 'user', text })
  input.value = ''
  sent.value = ''
  busy.value = true
  try {
    if (stream.value) {
      let done: ChatResponse | null = null
      await apiClient.streamSse(
        endpoint.value,
        { body: { session_id: sessionId.value || undefined, message: text, stream: true } },
        (event) => {
          if (event.event === 'meta') {
            const meta = JSON.parse(event.data) as { session_id?: string }
            if (meta.session_id) {
              sessionId.value = meta.session_id
              localStorage.setItem(SESSION_KEY, meta.session_id)
            }
          } else if (event.event === 'delta') {
            try {
              sent.value += String((JSON.parse(event.data) as { delta?: string }).delta ?? '')
            } catch {
              sent.value += event.data
            }
          } else if (event.event === 'task') {
            try {
              mergeTask(JSON.parse(event.data) as Record<string, any>)
            } catch {
              // Ignore malformed task snapshots; the done event and snapshot API recover state.
            }
          } else if (event.event === 'done') {
            try {
              done = JSON.parse(event.data) as ChatResponse
            } catch {
              done = { session_id: sessionId.value, reply: sent.value, pending_confirm: false, pending_preview: '', pending_tool: '', pending_action: null }
            }
          }
        },
      )
      const response = done ?? { session_id: sessionId.value, reply: sent.value, pending_confirm: false, pending_preview: '', pending_tool: '', pending_action: null }
      remember(response)
      messages.value.push({ role: 'assistant', text: response.reply || sent.value })
    } else {
      const response = await api.chat({ session_id: sessionId.value || undefined, message: text }, workspaceId.value)
      remember(response)
      messages.value.push({ role: 'assistant', text: response.reply })
    }
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}

async function decide(action: PendingAction, decision: string) {
  if (!sessionId.value) return
  error.value = null
  busy.value = true
  try {
    if (action.irreversible && decision === 'confirm' && !acknowledged.value[action.action_id]) {
      error.value = new Error('该操作不可逆，请先勾选二次确认')
      return
    }
    const response = await api.action(
      {
        session_id: sessionId.value,
        action_id: action.action_id,
        decision,
        acknowledged_irreversible: action.irreversible ? Boolean(acknowledged.value[action.action_id]) : undefined,
        confirmation_level: action.irreversible ? 2 : undefined,
      },
      workspaceId.value,
    )
    remember(response)
    messages.value.push({ role: 'assistant', text: response.reply })
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}

async function refreshTasks() {
  if (!sessionId.value) return
  try {
    const snapshot = (await api.tasks(sessionId.value, workspaceId.value)) as Record<string, any>
    if (Array.isArray(snapshot.pending_actions)) pendingActions.value = snapshot.pending_actions as PendingAction[]
    if (Array.isArray(snapshot.tasks)) tasks.value = snapshot.tasks as Array<Record<string, any>>
  } catch {
    // A stale local session is not an error on page entry.
  }
}

onMounted(async () => {
  try {
    workspaces.value = (await api.workspaces()) as unknown as Array<Record<string, any>>
  } catch {
    workspaces.value = []
  }
  await refreshTasks()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 客服</div><h1>商城与账户助手</h1></div>
    <div class="row">
      <select v-model="workspaceId" aria-label="工作空间">
        <option :value="undefined">普通买家对话</option>
        <option v-for="ws in workspaces" :key="ws.workspace_id ?? ws.id" :value="Number(ws.workspace_id ?? ws.id)">
          {{ ws.name ?? ws.workspace_name ?? ws.id }}
        </option>
      </select>
      <label class="row"><input v-model="stream" type="checkbox" /> 流式输出</label>
    </div>
  </div>
  <ErrorNotice :error="error" />
  <div class="chat panel">
    <aside class="threads" style="padding:16px">
      <h3>会话</h3>
      <small v-if="sessionId">当前会话 {{ sessionId }}</small>
      <p>可以在对话中搜索商品、比较商品、查看订单与优惠券；改购物车或申请售后会先展示确认卡片。</p>
    </aside>
    <section class="conversation">
      <div class="stack" style="flex:1;overflow:auto">
        <div v-if="!messages.length" class="note">例如：“帮我找一下桌灯”“看看我最近的订单”。</div>
        <div v-for="(message, index) in messages" :key="index" class="bubble" :class="{ mine: message.role === 'user' }">
          {{ message.text }}
        </div>
        <div v-if="busy && sent" class="bubble">{{ sent }}</div>
      </div>
      <div v-if="pendingActions.length" class="stack mt">
        <article v-for="action in pendingActions" :key="action.action_id" class="panel" style="margin:0">
          <div class="row between">
            <b>{{ action.display_name || action.tool }}</b>
            <StatusBadge :status="action.status" />
          </div>
          <p>{{ action.preview }}</p>
          <small v-if="action.expires_at">有效至 {{ formatDate(action.expires_at) }}</small>
          <label v-if="action.irreversible" class="row mt">
            <input v-model="acknowledged[action.action_id]" type="checkbox" />
            <span>我已知晓该操作不可逆，确认继续</span>
          </label>
          <div class="row mt">
            <button class="btn" :disabled="busy" @click="decide(action, 'confirm')">确认</button>
            <button class="btn ghost" :disabled="busy" @click="decide(action, 'cancel')">取消</button>
            <button v-if="action.status === 'pending_confirmation'" class="btn ghost" :disabled="busy" @click="decide(action, 'pause')">暂停</button>
            <button v-if="action.status === 'paused' || action.status === 'failed'" class="btn ghost" :disabled="busy" @click="decide(action, 'resume')">恢复/重试</button>
          </div>
        </article>
      </div>
      <div v-if="tasks.length" class="stack mt">
        <article v-for="task in tasks.slice(-3)" :key="String(task.task_id)" class="panel" style="margin:0">
          <div class="row between">
            <b>{{ task.display_name || task.tool }}</b>
            <StatusBadge :status="String(task.state || '')" :label="String(task.running_label || task.state || '')" />
          </div>
          <small v-if="task.error">{{ task.error }}</small>
          <p v-else-if="task.result">{{ task.result }}</p>
        </article>
      </div>
      <form class="composer" @submit.prevent="send">
        <input v-model="input" class="input" style="flex:1" placeholder="发消息给 AI 客服" :disabled="busy" />
        <button class="btn" type="submit" :disabled="busy || !input.trim()">{{ busy ? '处理中…' : '发送' }}</button>
      </form>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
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
const notice = ref('')
const stream = ref(true)
const workspaces = ref<Array<Record<string, any>>>([])
const workspaceId = ref<number | undefined>(undefined)
const pendingActions = ref<PendingAction[]>([])
const tasks = ref<Array<Record<string, any>>>([])
const lastUserMessage = ref('')
const expiredNotice = ref(false)
const confirmTarget = ref<PendingAction | null>(null)
const now = ref(Date.now())
let ticker: ReturnType<typeof setInterval> | null = null
let abortController: AbortController | null = null

const endpoint = computed(() =>
  workspaceId.value ? `/api/ai/workspaces/${workspaceId.value}/chat` : '/api/ai/assistant/chat',
)

function statusLabel(status: string | undefined): string {
  const labels: Record<string, string> = {
    pending_confirmation: '待确认',
    awaiting_confirmation: '待确认',
    paused: '已暂停',
    running: '处理中',
    succeeded: '已完成',
    failed: '失败',
    cancelled: '已取消',
    expired: '已过期',
    pending: '待确认',
  }
  return labels[status ?? ''] ?? '处理中'
}

function expiresAt(action: PendingAction): number | null {
  if (!action.expires_at) return null
  const parsed = Date.parse(action.expires_at)
  return Number.isNaN(parsed) ? null : parsed
}

function remainingText(action: PendingAction): string {
  const deadline = expiresAt(action)
  if (deadline === null) return ''
  const remaining = Math.max(0, Math.ceil((deadline - now.value) / 1000))
  const minutes = Math.floor(remaining / 60)
  const seconds = remaining % 60
  return `${minutes}:${String(seconds).padStart(2, '0')}`
}

function pruneExpired() {
  if (!pendingActions.value.length) return
  const current = Date.now()
  let expired = false
  const active: PendingAction[] = []
  for (const action of pendingActions.value) {
    const deadline = expiresAt(action)
    if (deadline !== null && deadline <= current) {
      expired = true
    } else {
      active.push(action)
    }
  }
  if (expired) {
    pendingActions.value = active
    expiredNotice.value = true
  }
}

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
  if (pendingActions.value.length) expiredNotice.value = false
  if (Array.isArray(response.tasks)) tasks.value = response.tasks
}

function mergeTask(task: Record<string, any>) {
  if (!task || typeof task.task_id !== 'string') return
  const index = tasks.value.findIndex((item) => item.task_id === task.task_id)
  if (index >= 0) tasks.value.splice(index, 1, task)
  else tasks.value.push(task)
}

function clearConversation() {
  abortController?.abort()
  abortController = null
  busy.value = false
  sessionId.value = ''
  localStorage.removeItem(SESSION_KEY)
  messages.value = []
  pendingActions.value = []
  tasks.value = []
  sent.value = ''
  lastUserMessage.value = ''
  expiredNotice.value = false
  confirmTarget.value = null
  error.value = null
  notice.value = ''
}

async function ensureWorkspaceAccess(): Promise<boolean> {
  if (!workspaceId.value) return true
  try {
    const access = (await api.workspaceAccess(workspaceId.value)) as Record<string, unknown>
    if (access.can_use_ai === false) {
      error.value = new Error('当前工作空间没有使用 AI 的权限')
      return false
    }
    return true
  } catch (caught) {
    const status = (caught as { status?: number }).status
    if (status === 403) error.value = new Error('无权访问该工作空间')
    else if (status === 503) error.value = new Error('工作空间授权服务暂不可用，请稍后重试')
    else error.value = caught
    return false
  }
}

async function send() {
  const text = input.value.trim()
  if (!text || busy.value) return
  error.value = null
  notice.value = ''
  expiredNotice.value = false
  busy.value = true
  if (!(await ensureWorkspaceAccess())) {
    busy.value = false
    return
  }
  lastUserMessage.value = text
  messages.value.push({ role: 'user', text })
  input.value = ''
  sent.value = ''
  abortController = new AbortController()
  try {
    if (stream.value) {
      let done: ChatResponse | null = null
      const emptyResponse = (): ChatResponse => ({ session_id: sessionId.value, reply: sent.value, pending_confirm: false, pending_preview: '', pending_tool: '', pending_action: null })
      await apiClient.streamSse(
        endpoint.value,
        { body: { session_id: sessionId.value || undefined, message: text, stream: true }, signal: abortController.signal },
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
              done = emptyResponse()
            }
          }
        },
      )
      const response: ChatResponse = done ?? emptyResponse()
      remember(response)
      if (response.error) {
        error.value = new Error(response.error)
      }
      if (response.reply) {
        messages.value.push({ role: 'assistant', text: response.reply })
      } else if (!response.error && sent.value) {
        messages.value.push({ role: 'assistant', text: sent.value })
      }
    } else {
      const response = await api.chat(
        { session_id: sessionId.value || undefined, message: text, stream: false },
        workspaceId.value,
        abortController.signal,
      )
      remember(response)
      if (response.error) {
        error.value = new Error(response.error)
      }
      if (response.reply) messages.value.push({ role: 'assistant', text: response.reply })
    }
  } catch (caught) {
    if (caught instanceof DOMException && caught.name === 'AbortError') {
      notice.value = '已取消本次请求'
    } else if ((caught as { name?: string })?.name === 'AbortError') {
      notice.value = '已取消本次请求'
    } else {
      error.value = caught
    }
  } finally {
    abortController = null
    busy.value = false
  }
}

function cancelRequest() {
  abortController?.abort()
}

function requestDecision(action: PendingAction, decision: string) {
  if (decision === 'confirm' && action.irreversible) {
    confirmTarget.value = action
    return
  }
  void decide(action, decision, false)
}

async function confirmIrreversible() {
  const action = confirmTarget.value
  if (!action) return
  confirmTarget.value = null
  await decide(action, 'confirm', true)
}

async function decide(action: PendingAction, decision: string, acknowledgedIrreversible: boolean) {
  if (!sessionId.value) return
  error.value = null
  notice.value = ''
  busy.value = true
  try {
    const response = await api.action(
      {
        session_id: sessionId.value,
        action_id: action.action_id,
        decision,
        acknowledged_irreversible: acknowledgedIrreversible ? true : undefined,
        confirmation_level: acknowledgedIrreversible ? 2 : undefined,
      },
      workspaceId.value,
    )
    remember(response)
    if (response.error) error.value = new Error(response.error)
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

function repreview() {
  expiredNotice.value = false
  if (!lastUserMessage.value) return
  input.value = lastUserMessage.value
  void send()
}

function updateClock() {
  now.value = Date.now()
  pruneExpired()
}

watch(workspaceId, () => {
  clearConversation()
})

onMounted(async () => {
  ticker = setInterval(updateClock, 1000)
  try {
    workspaces.value = (await api.workspaces()) as unknown as Array<Record<string, any>>
  } catch {
    workspaces.value = []
  }
  await refreshTasks()
})

onUnmounted(() => {
  abortController?.abort()
  if (ticker) clearInterval(ticker)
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
      <button class="btn ghost" type="button" @click="clearConversation">新对话</button>
    </div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="notice" class="note">{{ notice }}</p>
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
      <div v-if="expiredNotice" class="panel mt" role="status">
        <div class="row between">
          <span>本次确认已过期，没有执行任何改动。</span>
          <button v-if="lastUserMessage" class="btn ghost" type="button" :disabled="busy" @click="repreview">重新预览</button>
        </div>
      </div>
      <div v-if="pendingActions.length" class="stack mt">
        <article v-for="action in pendingActions" :key="action.action_id" class="panel" style="margin:0">
          <div class="row between">
            <b>{{ action.display_name || action.running_label || '待确认操作' }}</b>
            <StatusBadge :status="action.status" :label="statusLabel(action.status)" />
          </div>
          <p>{{ action.preview }}</p>
          <small v-if="action.expires_at">剩余 {{ remainingText(action) }} · 有效至 {{ formatDate(action.expires_at) }}</small>
          <div class="row mt">
            <button class="btn" :disabled="busy" @click="requestDecision(action, 'confirm')">确认</button>
            <button class="btn ghost" :disabled="busy" @click="requestDecision(action, 'cancel')">取消</button>
            <button v-if="action.status === 'pending_confirmation'" class="btn ghost" :disabled="busy" @click="requestDecision(action, 'pause')">暂停</button>
            <button v-if="action.status === 'paused' || action.status === 'failed'" class="btn ghost" :disabled="busy" @click="requestDecision(action, 'resume')">恢复/重试</button>
          </div>
        </article>
      </div>
      <div v-if="tasks.length" class="stack mt">
        <article v-for="task in tasks.slice(-3)" :key="String(task.task_id)" class="panel" style="margin:0">
          <div class="row between">
            <b>{{ task.display_name || task.running_label || '任务处理中' }}</b>
            <StatusBadge :status="String(task.visible_state || task.state || '')" :label="statusLabel(String(task.visible_state || task.state || ''))" />
          </div>
          <small v-if="task.error">{{ task.error }}</small>
          <p v-else-if="task.result">{{ task.result }}</p>
        </article>
      </div>
      <form class="composer" @submit.prevent="send">
        <input v-model="input" class="input" style="flex:1" placeholder="发消息给 AI 客服" :disabled="busy" />
        <button v-if="busy" class="btn ghost" type="button" @click="cancelRequest">取消请求</button>
        <button class="btn" type="submit" :disabled="busy || !input.trim()">{{ busy ? '处理中…' : '发送' }}</button>
      </form>
    </section>
  </div>

  <div v-if="confirmTarget" class="modal-backdrop" role="dialog" aria-modal="true" aria-label="确认不可逆操作">
    <section class="modal panel">
      <div class="cap">二次确认</div>
      <h3>{{ confirmTarget.display_name || confirmTarget.running_label || '不可逆操作' }}</h3>
      <p>{{ confirmTarget.preview }}</p>
      <p class="note warn">该操作执行后不可恢复，请确认是否继续。</p>
      <div class="row">
        <button class="btn" type="button" :disabled="busy" @click="confirmIrreversible">我已知晓，确认执行</button>
        <button class="btn ghost" type="button" :disabled="busy" @click="confirmTarget = null">返回</button>
      </div>
    </section>
  </div>
</template>

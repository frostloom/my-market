<script setup lang="ts">
import { ref } from 'vue'
import type { ChatResponse, Json, PendingAction } from '@my-market/web-api-client'
import { ErrorNotice, StatusBadge, formatDate } from '@my-market/web-ui'
import { api, apiClient } from '../api'

interface AdminMessage {
  role: 'user' | 'assistant'
  text: string
  trace?: Array<Record<string, any>>
  telemetry?: Record<string, any>
  detailOpen?: boolean
}

const messages = ref<AdminMessage[]>([])
const pendingActions = ref<PendingAction[]>([])
const tasks = ref<Array<Record<string, any>>>([])
const input = ref('')
const sent = ref('')
const busy = ref(false)
const stream = ref(true)
const error = ref<unknown>(null)
const notice = ref('')
const sessionId = ref('')
const tenantId = ref<number>(1)
const abortController = ref<AbortController | null>(null)
const confirmTarget = ref<PendingAction | null>(null)

function remember(response: ChatResponse) {
  if (response.session_id) sessionId.value = response.session_id
  pendingActions.value = response.pending_actions?.length
    ? response.pending_actions
    : response.pending_action
      ? [response.pending_action]
      : []
  if (Array.isArray(response.tasks)) tasks.value = response.tasks as Array<Record<string, any>>
}
function appendAssistant(response: ChatResponse) {
  messages.value.push({
    role: 'assistant',
    text: response.reply,
    trace: Array.isArray(response.trace) ? response.trace as Array<Record<string, any>> : [],
    telemetry: response.telemetry && typeof response.telemetry === 'object'
      ? response.telemetry as Record<string, any>
      : undefined,
  })
}
function mergeTask(task: Record<string, any>) {
  if (!task || typeof task.task_id !== 'string') return
  const index = tasks.value.findIndex((item) => item.task_id === task.task_id)
  if (index >= 0) tasks.value.splice(index, 1, task)
  else tasks.value.push(task)
}
function statusLabel(status: unknown): string {
  const labels: Record<string, string> = {
    pending_confirmation: '待确认',
    awaiting_confirmation: '待确认',
    paused: '已暂停',
    running: '处理中',
    succeeded: '已完成',
    failed: '失败',
    cancelled: '已取消',
    expired: '已过期',
  }
  return labels[String(status ?? '')] ?? '处理中'
}
function telemetrySummary(telemetry: Record<string, any> | undefined): string {
  if (!telemetry) return ''
  const allowed = [
    'total_latency_ms', 'turn_stage', 'llm_calls', 'jev_enabled', 'jev_calls', 'jev_errors',
    'prompt_tokens', 'completion_tokens', 'total_tokens', 'cached_tokens',
  ]
  const summary: Record<string, unknown> = {}
  for (const key of allowed) {
    if (telemetry[key] !== undefined) summary[key] = telemetry[key]
  }
  return JSON.stringify(summary, null, 2)
}

async function send() {
  const text = input.value.trim()
  if (!text || busy.value) return
  busy.value = true
  error.value = null
  notice.value = ''
  messages.value.push({ role: 'user', text })
  input.value = ''
  sent.value = ''
  abortController.value = new AbortController()
  try {
    if (stream.value) {
      let done: ChatResponse | null = null
      const emptyResponse = (): ChatResponse => ({ session_id: sessionId.value, reply: sent.value, pending_confirm: false, pending_preview: '', pending_tool: '', pending_action: null })
      await apiClient.streamSse(
        '/api/ai/admin/chat',
        {
          body: { message: text, session_id: sessionId.value || undefined, tenant_id: Number(tenantId.value), stream: true },
          signal: abortController.value.signal,
        },
        (event) => {
          if (event.event === 'meta') {
            const meta = JSON.parse(event.data) as { session_id?: string }
            if (meta.session_id) sessionId.value = meta.session_id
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
              // Ignore malformed task snapshots; the done event recovers state.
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
      if (response.error) error.value = new Error(response.error)
      if (response.reply) appendAssistant(response)
      else if (sent.value) messages.value.push({ role: 'assistant', text: sent.value })
    } else {
      const response = await api.adminChat({
        message: text,
        session_id: sessionId.value || undefined,
        tenant_id: Number(tenantId.value),
      })
      remember(response)
      appendAssistant(response)
    }
  } catch (caught) {
    if (caught instanceof DOMException && caught.name === 'AbortError') notice.value = '已取消本次请求'
    else if ((caught as { name?: string })?.name === 'AbortError') notice.value = '已取消本次请求'
    else error.value = caught
  } finally {
    abortController.value = null
    busy.value = false
  }
}

function requestDecision(action: PendingAction, decision: string) {
  if (decision === 'confirm' && action.irreversible) {
    confirmTarget.value = action
    return
  }
  void decide(action, decision)
}

async function confirmIrreversible() {
  const action = confirmTarget.value
  if (!action) return
  confirmTarget.value = null
  await decide(action, 'confirm', true)
}

async function decide(action: PendingAction, decision: string, acknowledgedIrreversible = false) {
  if (!sessionId.value) return
  busy.value = true
  error.value = null
  notice.value = ''
  try {
    const response = (await api.adminPost('/actions', {
      session_id: sessionId.value,
      action_id: action.action_id,
      decision,
      tenant_id: Number(tenantId.value),
      acknowledged_irreversible: acknowledgedIrreversible ? true : undefined,
      confirmation_level: acknowledgedIrreversible ? 2 : undefined,
    })) as unknown as ChatResponse
    remember(response)
    if (response.error) error.value = new Error(response.error)
    if (response.reply) appendAssistant(response)
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}

async function refreshTasks() {
  if (!sessionId.value) return
  error.value = null
  try {
    const page = await api.adminGet<Json>('/tasks', { session_id: sessionId.value, tenant_id: Number(tenantId.value) })
    if (Array.isArray(page.tasks)) tasks.value = page.tasks as Array<Record<string, any>>
    if (Array.isArray(page.pending_actions)) pendingActions.value = page.pending_actions as PendingAction[]
  } catch (caught) {
    error.value = caught
  }
}

function resetConversation() {
  abortController.value?.abort()
  sessionId.value = ''
  messages.value = []
  pendingActions.value = []
  tasks.value = []
  sent.value = ''
  error.value = null
  notice.value = ''
  confirmTarget.value = null
}
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>运营助手</h1></div>
    <div class="row">
      <label class="field"><span>目标租户</span><input v-model.number="tenantId" type="number" min="1" /></label>
      <label class="row"><input v-model="stream" type="checkbox" /> 流式输出</label>
      <button class="btn ghost" type="button" @click="resetConversation">新对话</button>
    </div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="notice" class="note">{{ notice }}</p>
  <section class="panel">
    <div class="stack" style="min-height:320px">
      <div v-if="!messages.length" class="note">通过管理端入口调试 AI 客服与工具调用，响应保留 trace、遥测与资料编号供管理员查看。</div>
      <div v-for="(message, index) in messages" :key="index" class="bubble" :class="{ mine: message.role === 'user' }">
        <div>{{ message.text }}</div>
        <div v-if="message.role === 'assistant' && (message.trace?.length || message.telemetry)" class="mt">
          <button class="btn ghost" type="button" @click="message.detailOpen = !message.detailOpen">
            {{ message.detailOpen ? '收起调用过程' : '查看调用过程与遥测' }}
          </button>
          <div v-if="message.detailOpen" class="stack mt">
            <div v-if="message.trace?.length" class="scroll">
              <table>
                <thead><tr><th>工具</th><th>阶段</th><th>结果</th><th>确认</th><th>耗时</th><th>详情</th></tr></thead>
                <tbody>
                  <tr v-for="(step, stepIndex) in message.trace" :key="stepIndex">
                    <td><code>{{ step.tool }}</code></td>
                    <td>{{ step.phase || '-' }}</td>
                    <td>{{ step.outcome || '-' }}</td>
                    <td>{{ step.confirmed ? '是' : '否' }}</td>
                    <td>{{ step.duration_ms ?? '-' }} ms</td>
                    <td style="white-space:normal">{{ step.preview || '' }} {{ step.result || '' }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <pre v-if="message.telemetry" class="code">{{ telemetrySummary(message.telemetry) }}</pre>
          </div>
        </div>
      </div>
      <div v-if="busy && sent" class="bubble">{{ sent }}</div>
    </div>
    <div v-if="pendingActions.length" class="stack mt">
      <article v-for="action in pendingActions" :key="action.action_id" class="panel" style="margin:0">
        <div class="row between">
          <b>{{ action.display_name || action.tool }}</b>
          <StatusBadge :status="action.status" :label="statusLabel(action.status)" />
        </div>
        <p>{{ action.preview }}</p>
        <small v-if="action.expires_at">有效至 {{ formatDate(action.expires_at) }}</small>
        <div class="row mt">
          <button class="btn" :disabled="busy" @click="requestDecision(action, 'confirm')">确认</button>
          <button class="btn ghost" :disabled="busy" @click="requestDecision(action, 'cancel')">取消</button>
          <button v-if="action.status === 'pending_confirmation'" class="btn ghost" :disabled="busy" @click="requestDecision(action, 'pause')">暂停</button>
          <button v-if="action.status === 'paused' || action.status === 'failed'" class="btn ghost" :disabled="busy" @click="requestDecision(action, 'resume')">恢复/重试</button>
        </div>
      </article>
    </div>
    <div v-if="tasks.length" class="stack mt">
      <div class="row between">
        <h3>任务状态</h3>
        <button class="btn ghost" type="button" :disabled="!sessionId" @click="refreshTasks">刷新任务</button>
      </div>
      <article v-for="task in tasks" :key="String(task.task_id)" class="panel" style="margin:0">
        <div class="row between">
          <b>{{ task.display_name || task.running_label || task.tool }}</b>
          <StatusBadge :status="String(task.visible_state || task.state || '')" :label="statusLabel(task.visible_state || task.state)" />
        </div>
        <small v-if="task.subagent || task.tool">{{ task.subagent || '' }} · {{ task.tool || '' }}</small>
        <p v-if="task.error">{{ task.error }}</p>
        <p v-else-if="task.result">{{ task.result }}</p>
      </article>
    </div>
    <form class="composer" @submit.prevent="send">
      <input v-model="input" class="input" style="flex:1" placeholder="输入管理端消息" :disabled="busy" />
      <button v-if="busy" class="btn ghost" type="button" @click="abortController?.abort()">取消请求</button>
      <button class="btn" type="submit" :disabled="busy || !input.trim()">{{ busy ? '处理中…' : '发送' }}</button>
    </form>
  </section>

  <div v-if="confirmTarget" class="modal-backdrop" role="dialog" aria-modal="true" aria-label="确认不可逆操作">
    <section class="modal panel">
      <div class="cap">二次确认</div>
      <h3>{{ confirmTarget.display_name || confirmTarget.tool || '不可逆操作' }}</h3>
      <p>{{ confirmTarget.preview }}</p>
      <p class="note warn">该操作执行后不可恢复，请确认是否继续。</p>
      <div class="row">
        <button class="btn" type="button" :disabled="busy" @click="confirmIrreversible">我已知晓，确认执行</button>
        <button class="btn ghost" type="button" :disabled="busy" @click="confirmTarget = null">返回</button>
      </div>
    </section>
  </div>
</template>

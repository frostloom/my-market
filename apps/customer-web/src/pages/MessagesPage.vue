<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
import { openMessagingSocket, type MessagingSocketHandle } from '@my-market/web-api-client'
import { newEventId } from '@my-market/web-telemetry'
import { api, apiClient, telemetry } from '../api'
import { operationId } from '../ids'

const conversations = ref<Array<Record<string, any>>>([])
const active = ref<Record<string, any> | null>(null)
const messages = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)
const message = ref('')
const draft = ref('')
const blockReason = ref('')
const newShopId = ref<number | null>(null)
const newContextRef = ref<number | null>(null)
const POLL_INTERVAL_MS = 5000
let socket: MessagingSocketHandle | null = null
let poller: ReturnType<typeof setInterval> | null = null
let lastRead = { conversationId: 0, sequence: 0 }

async function refreshConversations() {
  conversations.value = (await api.conversations()) as unknown as Array<Record<string, any>>
  if (active.value) {
    const refreshed = conversations.value.find((item) => Number(item.conversationId) === Number(active.value?.conversationId))
    if (refreshed) active.value = refreshed
  }
}
async function load() {
  loading.value = true
  error.value = null
  try {
    await refreshConversations()
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function loadMessages(conversationId: number) {
  messages.value = (await api.messages(conversationId)) as unknown as Array<Record<string, any>>
  const lastSequence = messages.value.reduce((max, item) => Math.max(max, Number(item.sequence ?? 0)), 0)
  if (
    lastSequence > 0 &&
    active.value?.status !== 'CLOSED' &&
    (lastRead.conversationId !== conversationId || lastSequence > lastRead.sequence)
  ) {
    lastRead = { conversationId, sequence: lastSequence }
    await api.markConversationRead(conversationId, lastSequence).catch(() => undefined)
  }
}
async function pollConversations() {
  try {
    await refreshConversations()
    if (active.value) {
      await loadMessages(Number(active.value.conversationId))
    }
  } catch {
    // Keep the current view; the next polling tick or socket event recovers.
  }
}
async function open(conversation: Record<string, any>) {
  error.value = null
  message.value = ''
  try {
    active.value = conversation
    await loadMessages(Number(conversation.conversationId))
    telemetry.record('ConversationOpened', {
      open_observation_id: newEventId('copen'),
      conversation_id: Number(conversation.conversationId),
    })
    if (conversation.status === 'DRAFT') {
      const updated = (await api.openConversation(Number(conversation.conversationId), Number(conversation.version))) as Record<string, any>
      active.value = updated
      await load()
    }
  } catch (caught) {
    error.value = caught
  }
}
async function send() {
  if (!active.value || !draft.value.trim()) return
  error.value = null
  message.value = ''
  try {
    await api.sendMessage(Number(active.value.conversationId), {
      clientMessageId: operationId('msg'),
      body: draft.value.trim(),
    })
    telemetry.record('ConversationMessageSent', {
      message_observation_id: newEventId('cmsg'),
      conversation_id: Number(active.value.conversationId),
    })
    draft.value = ''
    await loadMessages(Number(active.value.conversationId))
  } catch (caught) {
    error.value = caught
  }
}
async function updateConversation(action: 'block' | 'unblock' | 'close') {
  if (!active.value) return
  error.value = null
  message.value = ''
  try {
    const id = Number(active.value.conversationId)
    let updated: Record<string, any>
    if (action === 'block') {
      if (!blockReason.value.trim()) {
        error.value = new Error('请填写屏蔽原因')
        return
      }
      updated = (await api.blockConversation(id, blockReason.value.trim())) as Record<string, any>
      blockReason.value = ''
      message.value = '会话已屏蔽'
    } else if (action === 'unblock') {
      updated = (await api.unblockConversation(id)) as Record<string, any>
      message.value = '会话已解除屏蔽'
    } else {
      updated = (await api.closeConversation(id)) as Record<string, any>
      message.value = '会话已关闭'
    }
    active.value = updated
    await load()
  } catch (caught) {
    error.value = caught
  }
}
async function create() {
  if (!newShopId.value || !newContextRef.value) return
  error.value = null
  message.value = ''
  try {
    const created = (await api.createConversation({
      contextKind: 'PRODUCT',
      contextRef: newContextRef.value,
      shopId: newShopId.value,
      operationId: operationId('conv'),
    })) as Record<string, any>
    await load()
    await open(created)
  } catch (caught) {
    error.value = caught
  }
}
function reportHref(item: Record<string, any>): string {
  const shopId = Number(active.value?.shopId ?? 0)
  return `/reports?targetType=MESSAGE&targetId=${Number(item.messageId)}&shopId=${shopId}&contentVersion=1`
}
function canSend(): boolean {
  if (!active.value) return false
  if (active.value.status === 'CLOSED' || active.value.status === 'BLOCKED') return false
  return !active.value.blockedBy
}
onMounted(async () => {
  await load()
  if (typeof api.socketTicket === 'function') {
    socket = openMessagingSocket(apiClient, {
      onMessage: (event) => {
        if (active.value && Number(active.value.conversationId) === event.conversationId) {
          void loadMessages(event.conversationId).catch((caught) => { error.value = caught })
        }
        void load().catch(() => undefined)
      },
    })
  }
  poller = setInterval(() => { void pollConversations() }, POLL_INTERVAL_MS)
})
onUnmounted(() => {
  if (poller) {
    clearInterval(poller)
    poller = null
  }
  socket?.close()
  socket = null
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">消息</div><h1>店铺会话</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <div class="chat panel">
    <aside class="threads" style="padding:16px">
      <h3>会话</h3>
      <EmptyState v-if="!conversations.length" title="暂无会话" />
      <div v-else class="stack">
        <button
          v-for="conversation in conversations"
          :key="conversation.conversationId"
          class="btn ghost"
          style="justify-content:space-between"
          @click="open(conversation)"
        >
          <span>店铺 {{ conversation.shopId }} · #{{ conversation.conversationId }}</span>
          <StatusBadge :status="conversation.status" />
        </button>
      </div>
      <h3 class="mt">发起新会话</h3>
      <div class="stack">
        <label class="field"><span>店铺 ID</span><input v-model.number="newShopId" class="input" type="number" min="1" /></label>
        <label class="field"><span>商品 ID</span><input v-model.number="newContextRef" class="input" type="number" min="1" /></label>
        <button class="btn" type="button" :disabled="!newShopId || !newContextRef" @click="create">发起会话</button>
      </div>
    </aside>
    <section class="conversation">
      <template v-if="active">
        <div class="row between">
          <h3>会话 #{{ active.conversationId }}</h3>
          <StatusBadge :status="active.status" />
        </div>
        <div class="toolbar">
          <button v-if="active.status !== 'BLOCKED' && active.status !== 'CLOSED' && !active.blockedBy" class="btn ghost" type="button" @click="updateConversation('block')">屏蔽会话</button>
          <button v-if="active.status === 'BLOCKED' || active.blockedBy" class="btn ghost" type="button" @click="updateConversation('unblock')">解除屏蔽</button>
          <button v-if="active.status !== 'CLOSED'" class="btn ghost" type="button" @click="updateConversation('close')">关闭会话</button>
        </div>
        <label v-if="active.status !== 'BLOCKED' && active.status !== 'CLOSED' && !active.blockedBy" class="field">
          <span>屏蔽原因</span>
          <input v-model="blockReason" class="input" placeholder="填写后可屏蔽该会话" />
        </label>
        <p v-if="active.blockedBy" class="note warn">会话已被 {{ active.blockedBy }} 屏蔽；解除后可继续发送。</p>
        <div class="stack mt" style="max-height:360px;overflow:auto">
          <div v-for="item in messages" :key="item.messageId" class="bubble">
            <div class="row between">
              <small>{{ item.sender }} · {{ formatDate(item.createdAt) }}</small>
              <router-link class="more" :to="reportHref(item)">举报</router-link>
            </div>
            <div>{{ item.body }}</div>
          </div>
        </div>
        <p v-if="!canSend()" class="note">当前会话已关闭或处于屏蔽状态，不能继续发送。</p>
        <form class="composer" @submit.prevent="send">
          <input v-model="draft" class="input" style="flex:1" placeholder="输入消息" :disabled="!canSend()" />
          <button class="btn" type="submit" :disabled="!canSend() || !draft.trim()">发送</button>
        </form>
      </template>
      <template v-else>
        <h3>选择或新建会话</h3>
        <p class="note">从左侧选择一个会话查看历史消息，或填写店铺与商品 ID 发起新会话。</p>
      </template>
    </section>
  </div>
</template>

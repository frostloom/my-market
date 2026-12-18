<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate } from '@my-market/web-ui'
import { newEventId } from '@my-market/web-telemetry'
import { api, telemetry } from '../api'
import { operationId } from '../ids'

const conversations = ref<Array<Record<string, any>>>([])
const active = ref<Record<string, any> | null>(null)
const messages = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)
const draft = ref('')
const newShopId = ref<number | null>(null)
const newContextRef = ref<number | null>(null)

async function load() {
  loading.value = true
  error.value = null
  try {
    conversations.value = (await api.conversations()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function open(conversation: Record<string, any>) {
  error.value = null
  try {
    active.value = conversation
    messages.value = (await api.messages(Number(conversation.conversationId)))
    telemetry.record('ConversationOpened', {
      open_observation_id: newEventId('copen'),
      conversation_id: Number(conversation.conversationId),
    }) as unknown as Array<Record<string, any>>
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
    messages.value = (await api.messages(Number(active.value.conversationId))) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  }
}
async function create() {
  if (!newShopId.value || !newContextRef.value) return
  error.value = null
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
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">消息</div><h1>店铺会话</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <div class="chat panel">
    <aside class="threads" style="padding:16px">
      <h3>会话</h3>
      <EmptyState v-if="!conversations.length" title="暂无会话" />
      <div v-else class="stack">
        <button v-for="conversation in conversations" :key="conversation.conversationId" class="btn ghost" style="justify-content:space-between" @click="open(conversation)">
          <span>店铺 {{ conversation.shopId }} · #{{ conversation.conversationId }}</span>
          <StatusBadge :status="conversation.status" />
        </button>
      </div>
    </aside>
    <section class="conversation">
      <template v-if="active">
        <h3>会话 #{{ active.conversationId }}</h3>
        <div class="stack mt" style="max-height:360px;overflow:auto">
          <div v-for="message in messages" :key="message.messageId" class="bubble">
            <small>{{ message.sender }} · {{ formatDate(message.createdAt) }}</small>
            <div>{{ message.body }}</div>
          </div>
        </div>
        <form class="composer" @submit.prevent="send">
          <input v-model="draft" class="input" style="flex:1" placeholder="输入消息" />
          <button class="btn" type="submit" :disabled="!draft.trim()">发送</button>
        </form>
      </template>
      <template v-else>
        <h3>选择或新建会话</h3>
        <div class="field-row mt">
          <label class="field"><span>店铺 ID</span><input v-model.number="newShopId" type="number" min="1" /></label>
          <label class="field"><span>商品 ID</span><input v-model.number="newContextRef" type="number" min="1" /></label>
          <button class="btn" :disabled="!newShopId || !newContextRef" @click="create">发起会话</button>
        </div>
      </template>
    </section>
  </div>
</template>

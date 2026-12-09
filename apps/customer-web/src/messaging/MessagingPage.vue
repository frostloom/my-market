<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiClient, ApiError } from '../shared/api'
import {
  CONVERSATION_STATUS_LABELS,
  blockConversation,
  closeConversation,
  createConversation,
  listConversations,
  listMessages,
  openConversation,
  sendMessage,
  unblockConversation,
  type Conversation,
  type Message,
} from './messaging'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'

/** The status colours: a blocked or closed thread is not waiting on anyone. */
const TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  DRAFT: 'slate',
  ACTIVE: 'pine',
  BLOCKED: 'seal',
  CLOSED: 'slate',
  PURGED: 'slate',
}

/**
 * The buyer's conversations with shops.
 *
 * <p>History is read from the durable store, never from the socket: the socket
 * only pushes a copy of a message already committed, so a reloaded page still
 * finds what was said. The page polls nothing and claims nothing — it sends,
 * then re-reads, and shows the server's answer.
 *
 * <p>Opening a draft is what snapshots the shop's staff as participants; until
 * then the thread is the buyer's alone, which is why the page offers "打开" on a
 * draft and "发送" only on an active one.
 */
const props = defineProps<{ api: ApiClient }>()

const conversations = ref<Conversation[]>([])
const messages = ref<Message[]>([])
const selected = ref<Conversation | null>(null)
const error = ref('')
const notice = ref('')
const busy = ref(false)
/** Whether the list read has answered. An unreachable API is not "no chats". */
const loaded = ref(false)

const draftKind = ref<Conversation['contextKind']>('ORDER')
const draftRef = ref('')
const draftShop = ref('')
const body = ref('')

async function load() {
  error.value = ''
  busy.value = true
  try {
    conversations.value = await listConversations(props.api)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '会话加载失败'
  } finally {
    busy.value = false
  }
}

async function openThread(conversation: Conversation) {
  error.value = ''
  busy.value = true
  try {
    selected.value = conversation
    messages.value = await listMessages(props.api, conversation.conversationId)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '消息加载失败'
  } finally {
    busy.value = false
  }
}

async function draft() {
  error.value = ''
  notice.value = ''
  const ref = Number(draftRef.value)
  const shop = Number(draftShop.value)
  if (!Number.isInteger(ref) || ref <= 0 || !Number.isInteger(shop) || shop <= 0) {
    error.value = '请填写对象编号和店铺编号'
    return
  }
  busy.value = true
  try {
    const created = await createConversation(props.api, draftKind.value, ref, shop)
    notice.value = '会话已创建，打开后即可发送'
    draftRef.value = ''
    draftShop.value = ''
    await load()
    await openThread(created)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '创建会话失败'
  } finally {
    busy.value = false
  }
}

async function open() {
  if (!selected.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    const opened = await openConversation(
      props.api,
      selected.value.conversationId,
      selected.value.version,
    )
    selected.value = opened
    notice.value = '会话已打开'
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '打开会话失败'
  } finally {
    busy.value = false
  }
}

async function send() {
  if (!selected.value) {
    return
  }
  error.value = ''
  notice.value = ''
  if (!body.value.trim()) {
    error.value = '消息不能为空'
    return
  }
  busy.value = true
  try {
    await sendMessage(props.api, selected.value.conversationId, body.value)
    body.value = ''
    messages.value = await listMessages(props.api, selected.value.conversationId)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '发送失败'
  } finally {
    busy.value = false
  }
}

async function block() {
  if (!selected.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    selected.value = await blockConversation(props.api, selected.value.conversationId, '买家屏蔽')
    notice.value = '已屏蔽，历史仍可查看'
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '屏蔽失败'
  } finally {
    busy.value = false
  }
}

async function unblock() {
  if (!selected.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    selected.value = await unblockConversation(props.api, selected.value.conversationId)
    notice.value = '已解除屏蔽'
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '解除屏蔽失败'
  } finally {
    busy.value = false
  }
}

async function close() {
  if (!selected.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    selected.value = await closeConversation(props.api, selected.value.conversationId)
    notice.value = '会话已关闭'
    await load()
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '关闭失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="messaging">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <h1>与商家沟通</h1>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <div class="layout">
      <aside class="threads">
        <section class="draft">
          <h2>发起会话</h2>
          <label class="field">
            对象类型
            <select v-model="draftKind" data-test="draft-kind">
              <option value="ORDER">订单</option>
              <option value="PRODUCT">商品</option>
              <option value="AFTER_SALE">售后</option>
            </select>
          </label>
          <div class="draft__pair">
            <label class="field">
              对象编号
              <input v-model="draftRef" data-test="draft-ref" inputmode="numeric" />
            </label>
            <label class="field">
              店铺编号
              <input v-model="draftShop" data-test="draft-shop" inputmode="numeric" />
            </label>
          </div>
          <button type="button" class="btn-primary" data-test="draft" :disabled="busy" @click="draft">
            创建会话
          </button>
        </section>

        <h2 class="threads__title">我的会话</h2>
        <p v-if="loaded && conversations.length === 0 && !busy" class="threads__empty" data-test="no-conversations">
          暂无会话
        </p>
        <ul v-else class="threads__list">
          <li
            v-for="conversation in conversations"
            :key="conversation.conversationId"
            data-test="conversation"
          >
            <button
              type="button"
              class="thread"
              :class="{ 'is-current': selected?.conversationId === conversation.conversationId }"
              :data-test="`select-${conversation.conversationId}`"
              :disabled="busy"
              @click="openThread(conversation)"
            >
              <span class="thread__ref">
                {{ conversation.contextKind }} {{ conversation.contextRef }}
              </span>
              <span class="thread__meta">
                <span data-test="conversation-status">
                  {{ CONVERSATION_STATUS_LABELS[conversation.status] ?? conversation.status }}
                </span>
                <span data-test="conversation-shop">店铺 {{ conversation.shopId }}</span>
              </span>
            </button>
          </li>
        </ul>
      </aside>

      <section v-if="selected" class="thread-pane" data-test="thread">
        <header class="thread-pane__head">
          <h2>
            {{ selected.contextKind }} {{ selected.contextRef }}
            <StatusPill
              data-test="thread-status"
              :label="CONVERSATION_STATUS_LABELS[selected.status] ?? selected.status"
              :tone="TONES[selected.status] ?? 'slate'"
            />
          </h2>
          <button
            v-if="selected.status === 'DRAFT'"
            type="button"
            class="btn-primary"
            data-test="open"
            :disabled="busy"
            @click="open"
          >
            打开会话
          </button>
        </header>

        <ol class="messages" data-test="messages">
          <li
            v-for="message in messages"
            :key="message.messageId"
            class="bubble"
            :class="{ 'bubble--mine': message.sender !== 'MERCHANT' }"
            data-test="message"
          >
            <span class="bubble__sender" data-test="message-sender">{{ message.sender }}</span>
            <p class="bubble__body" data-test="message-body">{{ message.body }}</p>
          </li>
        </ol>
        <p v-if="messages.length === 0" class="messages__empty">还没有消息。</p>

        <form v-if="selected.status === 'ACTIVE'" class="send" @submit.prevent="send">
          <input v-model="body" data-test="body" placeholder="输入消息" aria-label="消息" />
          <button type="button" class="btn-primary" data-test="send" :disabled="busy" @click="send">
            发送
          </button>
        </form>

        <div class="actions">
          <button
            v-if="selected.status === 'ACTIVE'"
            type="button"
            class="btn-quiet"
            data-test="block"
            :disabled="busy"
            @click="block"
          >
            屏蔽
          </button>
          <button
            v-if="selected.status === 'BLOCKED'"
            type="button"
            class="btn-quiet"
            data-test="unblock"
            :disabled="busy"
            @click="unblock"
          >
            解除屏蔽
          </button>
          <button
            v-if="selected.status !== 'CLOSED' && selected.status !== 'PURGED'"
            type="button"
            class="btn-quiet is-seal"
            data-test="close"
            :disabled="busy"
            @click="close"
          >
            关闭会话
          </button>
        </div>
      </section>

      <section v-else class="thread-pane thread-pane--idle">
        <p>从左侧选一个会话，或发起新的会话。</p>
      </section>
    </div>
  </div>
</template>

<style scoped>
.messaging {
  max-width: 68rem;
}

.head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.layout {
  display: grid;
  grid-template-columns: 20rem minmax(0, 1fr);
  gap: 1rem;
  align-items: start;
}

/* ---- left: new thread and the list ---- */

.threads {
  padding: 1rem 1rem 1.25rem;
  border-radius: var(--radius);
  background: var(--surface);
  min-width: 0;
}

.draft {
  display: grid;
  gap: 0.6rem;
  padding-bottom: 1rem;
  border-bottom: 1px solid var(--rule);
  /* An input's default width is wider than this column; let the column win. */
  min-width: 0;
}

.draft .field {
  min-width: 0;
}

.draft input,
.draft select {
  width: 100%;
  min-width: 0;
}

.draft h2 {
  font-size: 14px;
  font-weight: 600;
}

.draft__pair {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0.5rem;
}

.draft button {
  justify-self: start;
  height: 32px;
  font-size: 13px;
}

.threads__title {
  margin: 1rem 0 0.6rem;
  font-size: 14px;
  font-weight: 600;
}

.threads__empty {
  padding: 1.25rem 0;
  text-align: center;
  color: var(--ink-3);
  font-size: 13px;
}

.threads__list {
  display: grid;
  gap: 0.2rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

.thread {
  display: grid;
  justify-items: start;
  gap: 0.15rem;
  width: 100%;
  height: auto;
  padding: 0.55rem 0.65rem;
  border: none;
  border-radius: var(--radius-sm);
  background: transparent;
  text-align: left;
}

.thread:hover:not(.is-current) {
  background: var(--surface-2);
  color: var(--ink);
}

.thread.is-current {
  background: var(--brand-soft);
  color: var(--brand);
}

.thread__ref {
  font-size: 13.5px;
}

.thread__meta {
  display: flex;
  gap: 0.6rem;
  color: var(--ink-3);
  font-size: 12px;
}

/* ---- right: the conversation ---- */

.thread-pane {
  display: flex;
  flex-direction: column;
  min-height: 26rem;
  padding: 1.1rem 1.25rem 1.25rem;
  border-radius: var(--radius);
  background: var(--surface);
}

.thread-pane--idle {
  align-items: center;
  justify-content: center;
  color: var(--ink-3);
  font-size: 13px;
}

.thread-pane__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
  padding-bottom: 0.85rem;
  border-bottom: 1px solid var(--rule);
}

.thread-pane__head h2 {
  display: flex;
  align-items: center;
  gap: 0.6rem;
  font-size: 15px;
  font-weight: 600;
}

.messages {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 0.65rem;
  margin: 0;
  padding: 1rem 0;
  list-style: none;
}

.messages__empty {
  padding: 1.5rem 0;
  text-align: center;
  color: var(--ink-3);
  font-size: 13px;
}

.bubble {
  align-self: flex-start;
  max-width: 78%;
}

.bubble--mine {
  align-self: flex-end;
}

.bubble__sender {
  color: var(--ink-3);
  font-size: 11.5px;
}

.bubble__body {
  margin-top: 0.15rem;
  padding: 0.5rem 0.75rem;
  border-radius: var(--radius);
  background: var(--surface-2);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 13.5px;
}

.bubble--mine .bubble__body {
  background: var(--brand-soft);
  color: var(--ink);
}

.send {
  display: flex;
  gap: 0.5rem;
  padding-top: 0.85rem;
  border-top: 1px solid var(--rule);
}

.send input {
  flex: 1;
  height: 36px;
}

.actions {
  display: flex;
  gap: 0.4rem;
  margin-top: 0.85rem;
  padding-top: 0.85rem;
  border-top: 1px solid var(--rule);
}

.actions button {
  height: 30px;
  font-size: 12.5px;
}

@media (max-width: 860px) {
  .layout {
    grid-template-columns: 1fr;
  }
}
</style>

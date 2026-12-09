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
  <main class="messaging">
    <h1>与商家沟通</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <section class="compose">
      <h2>发起会话</h2>
      <label>
        对象类型
        <select v-model="draftKind" data-test="draft-kind">
          <option value="ORDER">订单</option>
          <option value="PRODUCT">商品</option>
          <option value="AFTER_SALE">售后</option>
        </select>
      </label>
      <label>
        对象编号
        <input v-model="draftRef" data-test="draft-ref" inputmode="numeric" />
      </label>
      <label>
        店铺编号
        <input v-model="draftShop" data-test="draft-shop" inputmode="numeric" />
      </label>
      <button type="button" data-test="draft" :disabled="busy" @click="draft">创建</button>
    </section>

    <section>
      <h2>我的会话</h2>
      <p v-if="loaded && conversations.length === 0 && !busy" data-test="no-conversations">
        暂无会话
      </p>
      <ul>
        <li v-for="conversation in conversations" :key="conversation.conversationId" data-test="conversation">
          <button
            type="button"
            :data-test="`select-${conversation.conversationId}`"
            :disabled="busy"
            @click="openThread(conversation)"
          >
            {{ conversation.contextKind }} {{ conversation.contextRef }}
          </button>
          <span data-test="conversation-status">
            {{ CONVERSATION_STATUS_LABELS[conversation.status] ?? conversation.status }}
          </span>
          <span data-test="conversation-shop">店铺 {{ conversation.shopId }}</span>
        </li>
      </ul>
    </section>

    <section v-if="selected" data-test="thread">
      <h2>
        {{ selected.contextKind }} {{ selected.contextRef }}
        <span data-test="thread-status">
          {{ CONVERSATION_STATUS_LABELS[selected.status] ?? selected.status }}
        </span>
      </h2>

      <button
        v-if="selected.status === 'DRAFT'"
        type="button"
        data-test="open"
        :disabled="busy"
        @click="open"
      >
        打开会话
      </button>

      <ol data-test="messages">
        <li v-for="message in messages" :key="message.messageId" data-test="message">
          <span data-test="message-sender">{{ message.sender }}</span>
          <span data-test="message-body">{{ message.body }}</span>
        </li>
      </ol>

      <label v-if="selected.status === 'ACTIVE'">
        消息
        <input v-model="body" data-test="body" />
      </label>
      <button
        v-if="selected.status === 'ACTIVE'"
        type="button"
        data-test="send"
        :disabled="busy"
        @click="send"
      >
        发送
      </button>

      <div class="actions">
        <button
          v-if="selected.status === 'ACTIVE'"
          type="button"
          data-test="block"
          :disabled="busy"
          @click="block"
        >
          屏蔽
        </button>
        <button
          v-if="selected.status === 'BLOCKED'"
          type="button"
          data-test="unblock"
          :disabled="busy"
          @click="unblock"
        >
          解除屏蔽
        </button>
        <button
          v-if="selected.status !== 'CLOSED' && selected.status !== 'PURGED'"
          type="button"
          data-test="close"
          :disabled="busy"
          @click="close"
        >
          关闭会话
        </button>
      </div>
    </section>
  </main>
</template>

<style scoped>
.messaging {
  max-width: 48rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

.compose {
  display: grid;
  gap: 0.5rem;
  margin-bottom: 2rem;
}

label {
  display: grid;
  gap: 0.25rem;
}

ul,
ol {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
  align-items: center;
  padding: 0.4rem 0;
  border-bottom: 1px solid #eee;
}

.actions {
  display: flex;
  gap: 0.5rem;
  margin-top: 1rem;
}
</style>

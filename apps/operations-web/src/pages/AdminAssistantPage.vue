<script setup lang="ts">
import { ref } from 'vue'
import { ErrorNotice, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'

const messages = ref<Array<{ role: 'user' | 'assistant'; text: string }>>([])
const input = ref('')
const busy = ref(false)
const error = ref<unknown>(null)
const sessionId = ref('')
const tenantId = ref<number>(1)

async function send() {
  const text = input.value.trim()
  if (!text || busy.value) return
  busy.value = true
  error.value = null
  messages.value.push({ role: 'user', text })
  input.value = ''
  try {
    const response = await api.adminChat({ message: text, session_id: sessionId.value || undefined, tenant_id: Number(tenantId.value) })
    sessionId.value = response.session_id
    messages.value.push({ role: 'assistant', text: response.reply })
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>运营助手</h1></div>
    <label class="field"><span>目标租户</span><input v-model.number="tenantId" type="number" min="1" /></label>
  </div>
  <ErrorNotice :error="error" />
  <section class="panel">
    <div class="stack" style="min-height:320px">
      <div v-if="!messages.length" class="note">通过管理端入口调试 AI 客服与工具调用，响应保留 trace 与遥测供管理员查看。</div>
      <div v-for="(message, index) in messages" :key="index" class="bubble" :class="{ mine: message.role === 'user' }">
        {{ message.text }}
      </div>
    </div>
    <form class="composer" @submit.prevent="send">
      <input v-model="input" class="input" style="flex:1" placeholder="输入管理端消息" :disabled="busy" />
      <button class="btn" type="submit" :disabled="busy || !input.trim()">{{ busy ? '处理中…' : '发送' }}</button>
    </form>
  </section>
</template>

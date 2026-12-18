<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { apiClient } from '../api'

const conversations = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const error = ref<unknown>(null)

onMounted(async () => {
  try {
    conversations.value = (await apiClient.get('/api/conversations')) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">商家中心</div><h1>买家消息</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!conversations.length" title="暂无会话" hint="当前账号参与的店铺会话会显示在这里。" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>会话</th><th>店铺</th><th>上下文</th><th>状态</th><th>参与者</th></tr></thead>
        <tbody>
          <tr v-for="conversation in conversations" :key="conversation.conversationId">
            <td>#{{ conversation.conversationId }}</td>
            <td>{{ conversation.shopId }}</td>
            <td>{{ conversation.contextKind }} #{{ conversation.contextRef }}</td>
            <td><StatusBadge :status="conversation.status" /></td>
            <td>{{ (conversation.participants ?? []).join(', ') }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

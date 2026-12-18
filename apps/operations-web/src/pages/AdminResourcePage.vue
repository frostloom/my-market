<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState } from '@my-market/web-ui'
import { api } from '../api'

const props = defineProps<{ title: string; endpoint: string; postPath?: string }>()
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const data = ref<unknown>(null)
const body = ref('{\n  \n}')

async function load() {
  loading.value = true
  error.value = null
  try {
    data.value = await api.adminGet(props.endpoint)
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function submit() {
  if (!props.postPath) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const parsed = JSON.parse(body.value) as Record<string, unknown>
    await api.adminPost(props.postPath, parsed)
    message.value = '已提交'
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
function pretty(): string {
  if (data.value === undefined || data.value === null) return '（空）'
  if (typeof data.value === 'string') return data.value
  return JSON.stringify(data.value, null, 2)
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>{{ title }}</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section v-if="postPath" class="panel">
    <h3>提交配置与命令</h3>
    <label class="field mt"><span>JSON 请求体</span><textarea v-model="body" rows="6"></textarea></label>
    <button class="btn mt" :disabled="busy" @click="submit">提交</button>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="data === null || data === undefined" title="暂无数据" />
  <section v-else class="panel">
    <pre class="code">{{ pretty() }}</pre>
  </section>
</template>

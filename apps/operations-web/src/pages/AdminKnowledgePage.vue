<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState } from '@my-market/web-ui'
import type { Json } from '@my-market/web-api-client'
import { api } from '../api'

interface KnowledgeDoc {
  id: string
  title: string
  version: string
  status: string
  reviewed_at: string
  scope: string
  aliases: string[]
  sources: Array<{ path: string; symbol: string }>
  paragraphs: string[]
  updated_by?: string
  updated_at?: string
}

const docs = ref<KnowledgeDoc[]>([])
const loading = ref(false)
const saving = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const form = ref({
  id: '',
  title: '',
  scope: '',
  aliases: '',
  paragraphs: '',
  sourcePath: 'ops/knowledge/manual',
  sourceSymbol: 'manual',
})

async function load() {
  loading.value = true
  error.value = null
  try {
    const data = (await api.adminGet<Json>('/knowledge')) as { items?: KnowledgeDoc[] }
    docs.value = data.items ?? []
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}

async function save() {
  saving.value = true
  error.value = null
  message.value = ''
  try {
    await api.adminPost('/knowledge', {
      id: form.value.id.trim() || undefined,
      title: form.value.title.trim(),
      version: '1.0.0',
      status: 'approved',
      reviewed_at: new Date().toISOString().slice(0, 10),
      scope: form.value.scope.trim(),
      aliases: form.value.aliases.split(',').map((value) => value.trim()).filter(Boolean),
      sources: [{ path: form.value.sourcePath.trim(), symbol: form.value.sourceSymbol.trim() }],
      paragraphs: form.value.paragraphs.split('\n').map((value) => value.trim()).filter(Boolean),
    })
    message.value = '已保存并合并到知识子 Agent'
    form.value = { ...form.value, id: '', title: '', scope: '', aliases: '', paragraphs: '' }
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    saving.value = false
  }
}

async function remove(doc: KnowledgeDoc) {
  error.value = null
  message.value = ''
  try {
    await api.adminDelete(`/knowledge/${doc.id}`)
    message.value = `已删除 ${doc.id}`
    await load()
  } catch (caught) {
    error.value = caught
  }
}

function edit(doc: KnowledgeDoc) {
  form.value = {
    id: doc.id,
    title: doc.title,
    scope: doc.scope,
    aliases: doc.aliases.join(', '),
    paragraphs: doc.paragraphs.join('\n'),
    sourcePath: doc.sources[0]?.path ?? 'ops/knowledge/manual',
    sourceSymbol: doc.sources[0]?.symbol ?? 'manual',
  }
}

onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>运行时知识库</h1></div>
    <button class="btn ghost" type="button" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <h2>{{ form.id ? `编辑 ${form.id}` : '新增已审核规则' }}</h2>
    <form class="stack" @submit.prevent="save">
      <div class="row">
        <label class="field"><span>文档 ID（留空自动分配）</span><input v-model="form.id" class="input" placeholder="KB-001" /></label>
        <label class="field"><span>标题</span><input v-model="form.title" class="input" required /></label>
        <label class="field"><span>适用范围</span><input v-model="form.scope" class="input" required /></label>
      </div>
      <label class="field"><span>别名（逗号分隔）</span><input v-model="form.aliases" class="input" placeholder="退款多久到账, 退款时效" /></label>
      <label class="field"><span>规则段落（每行一段）</span><textarea v-model="form.paragraphs" rows="4" required></textarea></label>
      <div class="row">
        <label class="field"><span>来源路径</span><input v-model="form.sourcePath" class="input" required /></label>
        <label class="field"><span>来源符号</span><input v-model="form.sourceSymbol" class="input" required /></label>
      </div>
      <div class="row">
        <button class="btn" type="submit" :disabled="saving">{{ saving ? '保存中…' : '保存并发布' }}</button>
      </div>
    </form>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!docs.length" title="暂无运行时知识" hint="保存的文档会立即合并到知识子 Agent 的检索语料。" />
  <section v-else class="panel">
    <h2>已发布文档</h2>
    <div class="table-wrap">
      <table>
        <thead>
          <tr><th>ID</th><th>标题</th><th>范围</th><th>段落数</th><th>更新人</th><th>操作</th></tr>
        </thead>
        <tbody>
          <tr v-for="doc in docs" :key="doc.id">
            <td>{{ doc.id }}</td>
            <td>{{ doc.title }}</td>
            <td>{{ doc.scope }}</td>
            <td>{{ doc.paragraphs.length }}</td>
            <td>{{ doc.updated_by || '—' }}</td>
            <td>
              <button class="link" type="button" @click="edit(doc)">编辑</button>
              <button class="link" type="button" @click="remove(doc)">删除</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

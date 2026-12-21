<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const models = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const createForm = ref({
  vendor: '',
  model_id: '',
  name: '',
  input_price_cent: 0,
  output_price_cent: 0,
  context_len: 4096,
  tags: '',
})
const priceEdits = ref<Record<number, { input: number; output: number }>>({})

async function load() {
  loading.value = true
  error.value = null
  try {
    const data = (await api.adminGet('/models')) as { items?: Array<Record<string, any>> }
    models.value = data.items ?? []
    priceEdits.value = Object.fromEntries(models.value.map((model) => [
      Number(model.id),
      { input: Number(model.input_price_cent ?? 0), output: Number(model.output_price_cent ?? 0) },
    ]))
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function run(task: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await task()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
function formatTags(tags: unknown): string {
  if (Array.isArray(tags)) return tags.join('、')
  if (typeof tags !== 'string' || !tags.trim()) return ''
  try {
    const parsed = JSON.parse(tags)
    if (Array.isArray(parsed)) return parsed.join('、')
  } catch {
    return tags
  }
  return tags
}
async function createModel() {
  const form = createForm.value
  if (!form.vendor.trim() || !form.model_id.trim()) {
    error.value = new Error('请填写厂商和模型编号')
    return
  }
  if (!Number.isFinite(Number(form.context_len)) || Number(form.context_len) < 1) {
    error.value = new Error('上下文长度须为正整数')
    return
  }
  await api.adminPost('/models', {
    vendor: form.vendor.trim(),
    model_id: form.model_id.trim(),
    name: form.name.trim(),
    input_price_cent: Number(form.input_price_cent),
    output_price_cent: Number(form.output_price_cent),
    context_len: Number(form.context_len),
    tags: form.tags.split(',').map((tag) => tag.trim()).filter(Boolean),
  })
  message.value = '模型已创建'
  createForm.value = { vendor: '', model_id: '', name: '', input_price_cent: 0, output_price_cent: 0, context_len: 4096, tags: '' }
  await load()
}
async function toggleStatus(model: Record<string, any>) {
  const next = Number(model.status) === 0 ? 1 : 0
  await api.adminPost('/models/status', { id: Number(model.id), status: next })
  message.value = next === 0 ? '模型已上架' : '模型已下架'
  await load()
}
async function savePrice(model: Record<string, any>) {
  const edit = priceEdits.value[Number(model.id)]
  if (!edit) return
  await api.adminPost('/models/price', {
    id: Number(model.id),
    input_price_cent: Number(edit.input),
    output_price_cent: Number(edit.output),
  })
  message.value = `模型 ${model.model_id} 价格已更新`
  await load()
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>模型与定价</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <h3>新增模型</h3>
    <div class="field-row mt">
      <label class="field"><span>厂商</span><input v-model="createForm.vendor" class="input" placeholder="deepseek" /></label>
      <label class="field"><span>模型编号</span><input v-model="createForm.model_id" class="input" placeholder="deepseek-chat" /></label>
      <label class="field"><span>展示名称</span><input v-model="createForm.name" class="input" /></label>
      <label class="field"><span>输入价（分/百万 token）</span><input v-model.number="createForm.input_price_cent" class="input" type="number" min="0" /></label>
      <label class="field"><span>输出价（分/百万 token）</span><input v-model.number="createForm.output_price_cent" class="input" type="number" min="0" /></label>
      <label class="field"><span>上下文长度</span><input v-model.number="createForm.context_len" class="input" type="number" min="1" /></label>
      <label class="field"><span>标签（逗号分隔）</span><input v-model="createForm.tags" class="input" placeholder="文本,轻量" /></label>
      <button class="btn" type="button" :disabled="busy" @click="run(createModel)">创建模型</button>
    </div>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!models.length" title="暂无模型" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>ID</th><th>厂商</th><th>模型编号</th><th>展示名</th><th>输入价</th><th>输出价</th><th>上下文</th><th>标签</th><th>状态</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="model in models" :key="model.id">
            <td>#{{ model.id }}</td>
            <td>{{ model.vendor }}</td>
            <td><code>{{ model.model_id }}</code></td>
            <td>{{ model.name }}</td>
            <td>{{ formatMoney(Number(model.input_price_cent ?? 0)) }}</td>
            <td>{{ formatMoney(Number(model.output_price_cent ?? 0)) }}</td>
            <td>{{ model.context_len }}</td>
            <td>{{ formatTags(model.tags) || '-' }}</td>
            <td><StatusBadge :status="Number(model.status) === 0 ? 'ACTIVE' : 'DISABLED'" :label="Number(model.status) === 0 ? '上架' : '下架'" /></td>
            <td>
              <div class="row">
                <input v-model.number="priceEdits[Number(model.id)].input" type="number" min="0" style="width:90px" aria-label="输入价" />
                <input v-model.number="priceEdits[Number(model.id)].output" type="number" min="0" style="width:90px" aria-label="输出价" />
                <button class="btn ghost" type="button" :disabled="busy" @click="run(() => savePrice(model))">改价</button>
                <button class="btn ghost" type="button" :disabled="busy" @click="run(() => toggleStatus(model))">
                  {{ Number(model.status) === 0 ? '下架' : '上架' }}
                </button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

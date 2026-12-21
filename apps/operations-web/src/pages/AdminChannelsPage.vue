<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const channels = ref<Array<Record<string, any>>>([])
const breakers = ref<Array<Record<string, any>>>([])
const discovered = ref<Array<Record<string, any>>>([])
const discoverProviderId = ref<number | null>(null)
const importItems = ref<Record<string, { selected: boolean; input: number; output: number }>>({})
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const form = ref({
  name: '',
  base_url: '',
  models: '',
  upstream_key: '',
  weight: 1,
  status: 0,
  cost_in_cent: 0,
  cost_out_cent: 0,
})

async function load() {
  loading.value = true
  error.value = null
  try {
    const [channelData, breakerData] = await Promise.all([
      api.adminGet('/channels'),
      api.adminGet('/providers'),
    ])
    const channelView = channelData as { items?: Array<Record<string, any>> }
    channels.value = channelView.items ?? []
    breakers.value = Array.isArray(breakerData)
      ? breakerData as Array<Record<string, any>>
      : ((breakerData as { items?: Array<Record<string, any>> }).items ?? [])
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
function channelModels(channel: Record<string, any>): string[] {
  if (Array.isArray(channel.models)) return channel.models.map(String)
  if (typeof channel.models === 'string') {
    try {
      const parsed = JSON.parse(channel.models)
      if (Array.isArray(parsed)) return parsed.map(String)
    } catch {
      return channel.models.split(',').map((item) => item.trim()).filter(Boolean)
    }
  }
  return []
}
function editChannel(channel: Record<string, any>) {
  form.value = {
    name: String(channel.name ?? ''),
    base_url: String(channel.base_url ?? ''),
    models: channelModels(channel).join(','),
    upstream_key: '',
    weight: Number(channel.weight ?? 1),
    status: Number(channel.status ?? 0),
    cost_in_cent: Number(channel.cost_in_cent ?? 0),
    cost_out_cent: Number(channel.cost_out_cent ?? 0),
  }
  message.value = `已载入渠道 ${channel.name}，密钥留空将沿用现有配置`
}
async function saveChannel() {
  const models = form.value.models.split(',').map((item) => item.trim()).filter(Boolean)
  if (!form.value.name.trim() || !form.value.base_url.trim() || !models.length) {
    error.value = new Error('请填写渠道名称、上游地址和模型列表')
    return
  }
  await api.adminPost('/channels', {
    name: form.value.name.trim(),
    base_url: form.value.base_url.trim(),
    upstream_key: form.value.upstream_key,
    models: JSON.stringify(models),
    weight: Number(form.value.weight),
    status: Number(form.value.status),
    cost_in_cent: Number(form.value.cost_in_cent),
    cost_out_cent: Number(form.value.cost_out_cent),
  })
  message.value = '渠道已保存'
  form.value = { ...form.value, name: '', base_url: '', models: '', upstream_key: '' }
  await load()
}
async function deleteChannel(channel: Record<string, any>) {
  await api.adminDelete('/channels', { id: Number(channel.id) })
  message.value = `渠道 ${channel.name} 已删除`
  await load()
}
async function discover(channel: Record<string, any>) {
  discoverProviderId.value = Number(channel.id)
  const result = (await api.adminPost('/channels/discover', { provider_id: Number(channel.id) })) as Record<string, any>
  discovered.value = Array.isArray(result.models) ? result.models : []
  importItems.value = Object.fromEntries(discovered.value.map((model) => [
    String(model.model_id),
    { selected: !model.exists, input: 0, output: 0 },
  ]))
  message.value = `探测到 ${discovered.value.length} 个模型`
}
async function importModels() {
  if (!discoverProviderId.value) return
  const items = discovered.value
    .filter((model) => importItems.value[String(model.model_id)]?.selected)
    .map((model) => ({
      model_id: String(model.model_id),
      name: String(model.name ?? model.model_id),
      vendor: String(model.vendor ?? ''),
      context_len: Number(model.context_len ?? 0) || undefined,
      input_price_cent: Number(importItems.value[String(model.model_id)]?.input ?? 0),
      output_price_cent: Number(importItems.value[String(model.model_id)]?.output ?? 0),
    }))
  if (!items.length) {
    error.value = new Error('请至少选择一个待导入模型')
    return
  }
  const result = (await api.adminPost('/models/import', {
    provider_id: discoverProviderId.value,
    items,
  })) as Record<string, any>
  message.value = `导入完成：新增 ${(result.created ?? []).length}，跳过 ${(result.skipped ?? []).length}`
  await load()
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>渠道与熔断</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <h3>新增或更新渠道</h3>
    <div class="field-row mt">
      <label class="field"><span>渠道名称</span><input v-model="form.name" class="input" /></label>
      <label class="field"><span>上游地址</span><input v-model="form.base_url" class="input" placeholder="https://api.example.com/v1" /></label>
      <label class="field"><span>模型列表（逗号分隔）</span><input v-model="form.models" class="input" placeholder="deepseek-chat,*" /></label>
      <label class="field"><span>上游密钥（留空沿用）</span><input v-model="form.upstream_key" class="input" type="password" autocomplete="off" /></label>
      <label class="field"><span>权重</span><input v-model.number="form.weight" class="input" type="number" min="1" /></label>
      <label class="field">
        <span>状态</span>
        <select v-model.number="form.status">
          <option :value="0">启用</option>
          <option :value="1">停用</option>
          <option :value="2">熔断观察</option>
        </select>
      </label>
      <label class="field"><span>输入成本（分/百万 token）</span><input v-model.number="form.cost_in_cent" class="input" type="number" min="0" /></label>
      <label class="field"><span>输出成本（分/百万 token）</span><input v-model.number="form.cost_out_cent" class="input" type="number" min="0" /></label>
      <button class="btn" type="button" :disabled="busy" @click="run(saveChannel)">保存渠道</button>
    </div>
  </section>

  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!channels.length" title="暂无渠道" />
  <section v-else class="panel">
    <h3>渠道列表</h3>
    <div class="scroll mt">
      <table>
        <thead><tr><th>ID</th><th>名称</th><th>地址</th><th>模型</th><th>密钥</th><th>权重</th><th>成本</th><th>状态</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="channel in channels" :key="channel.id">
            <td>#{{ channel.id }}</td>
            <td>{{ channel.name }}</td>
            <td>{{ channel.base_url }}</td>
            <td>{{ channelModels(channel).join(', ') }}</td>
            <td>{{ channel.upstream_key || '—' }}</td>
            <td>{{ channel.weight }}</td>
            <td>{{ formatMoney(Number(channel.cost_in_cent ?? 0)) }} / {{ formatMoney(Number(channel.cost_out_cent ?? 0)) }}</td>
            <td><StatusBadge :status="Number(channel.status) === 0 ? 'ACTIVE' : 'DISABLED'" :label="Number(channel.status) === 0 ? '启用' : Number(channel.status) === 1 ? '停用' : '熔断'" /></td>
            <td>
              <div class="row">
                <button class="btn ghost" type="button" :disabled="busy" @click="editChannel(channel)">编辑</button>
                <button class="btn ghost" type="button" :disabled="busy" @click="run(() => discover(channel))">探测模型</button>
                <button class="btn ghost" type="button" :disabled="busy" @click="run(() => deleteChannel(channel))">删除</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>

  <section v-if="discovered.length" class="panel">
    <div class="row between">
      <h3>探测到的模型</h3>
      <button class="btn" type="button" :disabled="busy" @click="run(importModels)">导入所选模型</button>
    </div>
    <div class="scroll mt">
      <table>
        <thead><tr><th>选择</th><th>模型编号</th><th>名称</th><th>厂商</th><th>上下文</th><th>输入价（分）</th><th>输出价（分）</th><th>状态</th></tr></thead>
        <tbody>
          <tr v-for="model in discovered" :key="model.model_id">
            <td><input v-model="importItems[String(model.model_id)].selected" type="checkbox" :disabled="Boolean(model.exists)" /></td>
            <td><code>{{ model.model_id }}</code></td>
            <td>{{ model.name }}</td>
            <td>{{ model.vendor }}</td>
            <td>{{ model.context_len }}</td>
            <td><input v-model.number="importItems[String(model.model_id)].input" type="number" min="0" style="width:90px" /></td>
            <td><input v-model.number="importItems[String(model.model_id)].output" type="number" min="0" style="width:90px" /></td>
            <td><StatusBadge :status="model.exists ? 'EXISTS' : 'NEW'" :label="model.exists ? '已存在' : '待导入'" /></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>

  <section class="panel">
    <h3>熔断观测</h3>
    <EmptyState v-if="!breakers.length" title="暂无熔断信息" />
    <div v-else class="scroll mt">
      <table>
        <thead><tr><th>渠道</th><th>状态</th><th>失败次数</th><th>冷却至</th></tr></thead>
        <tbody>
          <tr v-for="breaker in breakers" :key="breaker.id ?? breaker.name">
            <td>{{ breaker.name ?? breaker.id }}</td>
            <td>{{ breaker.state ?? breaker.status ?? '-' }}</td>
            <td>{{ breaker.fail_count ?? breaker.failCount ?? 0 }}</td>
            <td>{{ breaker.cooldown_until ?? breaker.cooldownUntil ?? '-' }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

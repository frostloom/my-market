<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const plans = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const editingId = ref<number | null>(null)
const form = ref({
  Name: '',
  PlanType: 'recurring',
  PriceMoney: 29,
  ValidityDays: 30,
  RefreshHours: 5,
  WindowQuotaCent: 0,
  WeekQuotaCent: 0,
  CycleQuotaCent: 0,
  AllowedModels: '',
  TierQuota: '{}',
  Status: 0,
})

async function load() {
  loading.value = true
  error.value = null
  try {
    const data = (await api.adminGet('/plans')) as { items?: Array<Record<string, any>> }
    plans.value = data.items ?? []
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
function resetForm() {
  editingId.value = null
  form.value = {
    Name: '', PlanType: 'recurring', PriceMoney: 29, ValidityDays: 30, RefreshHours: 5,
    WindowQuotaCent: 0, WeekQuotaCent: 0, CycleQuotaCent: 0, AllowedModels: '', TierQuota: '{}', Status: 0,
  }
}
function edit(plan: Record<string, any>) {
  editingId.value = Number(plan.ID ?? plan.id)
  form.value = {
    Name: String(plan.Name ?? ''),
    PlanType: String(plan.PlanType ?? 'recurring'),
    PriceMoney: Number(plan.PriceMoney ?? 0),
    ValidityDays: Number(plan.ValidityDays ?? 30),
    RefreshHours: Number(plan.RefreshHours ?? 5),
    WindowQuotaCent: Number(plan.WindowQuotaCent ?? 0),
    WeekQuotaCent: Number(plan.WeekQuotaCent ?? 0),
    CycleQuotaCent: Number(plan.CycleQuotaCent ?? 0),
    AllowedModels: String(plan.AllowedModels ?? ''),
    TierQuota: String(plan.TierQuota ?? '{}'),
    Status: Number(plan.Status ?? 0),
  }
}
async function save() {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const payload: Record<string, unknown> = {
      ...form.value,
      PriceMoney: Number(form.value.PriceMoney),
      ValidityDays: Number(form.value.ValidityDays),
      RefreshHours: Number(form.value.RefreshHours),
      WindowQuotaCent: Number(form.value.WindowQuotaCent),
      WeekQuotaCent: Number(form.value.WeekQuotaCent),
      CycleQuotaCent: Number(form.value.CycleQuotaCent),
      Status: Number(form.value.Status),
    }
    if (editingId.value) payload.ID = editingId.value
    await api.adminPost('/plans', payload)
    message.value = editingId.value ? '套餐已更新' : '套餐已创建'
    resetForm()
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>套餐管理</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <div class="row between">
      <h3>{{ editingId ? `编辑套餐 #${editingId}` : '新建套餐' }}</h3>
      <button v-if="editingId" class="btn ghost" type="button" @click="resetForm">取消编辑</button>
    </div>
    <div class="field-row mt">
      <label class="field"><span>套餐名称</span><input v-model="form.Name" class="input" /></label>
      <label class="field">
        <span>类型</span>
        <select v-model="form.PlanType"><option value="recurring">recurring</option></select>
      </label>
      <label class="field"><span>月费（元）</span><input v-model.number="form.PriceMoney" class="input" type="number" min="0" /></label>
      <label class="field"><span>周期天数</span><input v-model.number="form.ValidityDays" class="input" type="number" min="1" /></label>
      <label class="field"><span>额度刷新小时</span><input v-model.number="form.RefreshHours" class="input" type="number" min="1" /></label>
      <label class="field"><span>窗口额度（分）</span><input v-model.number="form.WindowQuotaCent" class="input" type="number" min="0" /></label>
      <label class="field"><span>周额度（分）</span><input v-model.number="form.WeekQuotaCent" class="input" type="number" min="0" /></label>
      <label class="field"><span>周期额度（分）</span><input v-model.number="form.CycleQuotaCent" class="input" type="number" min="0" /></label>
      <label class="field"><span>适用模型（JSON 数组）</span><input v-model="form.AllowedModels" class="input" placeholder='["deepseek-chat"]' /></label>
      <label class="field"><span>档次额度（JSON）</span><input v-model="form.TierQuota" class="input" placeholder='{"文本":100000}' /></label>
      <label class="field">
        <span>状态</span>
        <select v-model.number="form.Status">
          <option :value="0">启用</option>
          <option :value="1">停用</option>
        </select>
      </label>
      <button class="btn" type="button" :disabled="busy || !form.Name.trim()" @click="save">{{ editingId ? '保存修改' : '创建套餐' }}</button>
    </div>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!plans.length" title="暂无套餐" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>ID</th><th>名称</th><th>类型</th><th>月费</th><th>周期</th><th>窗口/周/周期额度</th><th>状态</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="plan in plans" :key="plan.ID ?? plan.id">
            <td>#{{ plan.ID ?? plan.id }}</td>
            <td>{{ plan.Name }}</td>
            <td>{{ plan.PlanType }}</td>
            <td>{{ formatMoney(Number(plan.PriceMoney ?? 0) * 100) }}</td>
            <td>{{ plan.ValidityDays }} 天 / {{ plan.RefreshHours }} 小时</td>
            <td>{{ formatMoney(Number(plan.WindowQuotaCent ?? 0)) }} / {{ formatMoney(Number(plan.WeekQuotaCent ?? 0)) }} / {{ formatMoney(Number(plan.CycleQuotaCent ?? 0)) }}</td>
            <td><StatusBadge :status="Number(plan.Status) === 0 ? 'ACTIVE' : 'DISABLED'" :label="Number(plan.Status) === 0 ? '启用' : '停用'" /></td>
            <td><button class="btn ghost" type="button" @click="edit(plan)">编辑</button></td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

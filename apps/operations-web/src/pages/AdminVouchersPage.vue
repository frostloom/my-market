<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const vouchers = ref<Array<Record<string, any>>>([])
const issued = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const form = ref({ amount_money: 10, count: 1, validity_days: 30 })

async function load() {
  loading.value = true
  error.value = null
  try {
    const data = (await api.adminGet('/vouchers')) as { items?: Array<Record<string, any>> }
    vouchers.value = data.items ?? []
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function generate() {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const data = (await api.adminPost('/vouchers', {
      amount_money: Number(form.value.amount_money),
      count: Number(form.value.count),
      validity_days: Number(form.value.validity_days),
    })) as { items?: Array<Record<string, any>> }
    issued.value = data.items ?? []
    message.value = `已生成 ${issued.value.length} 个兑换码，请立即保存`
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
    <div><div class="cap">AI 管理</div><h1>兑换码</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <h3>生成兑换码</h3>
    <div class="field-row mt">
      <label class="field"><span>面额（元）</span><input v-model.number="form.amount_money" class="input" type="number" min="1" /></label>
      <label class="field"><span>数量</span><input v-model.number="form.count" class="input" type="number" min="1" max="100" /></label>
      <label class="field"><span>有效期（天）</span><input v-model.number="form.validity_days" class="input" type="number" min="1" max="366" /></label>
      <button class="btn" type="button" :disabled="busy" @click="generate">生成兑换码</button>
    </div>
    <div v-if="issued.length" class="note mt">
      <strong>本次生成的兑换码（仅显示一次）：</strong>
      <div v-for="entry in issued" :key="entry.code" class="row between">
        <code>{{ entry.code }}</code>
        <span>{{ formatMoney(Number(entry.item?.amount_cent ?? 0)) }} · {{ formatDate(entry.item?.expires_at) }}</span>
      </div>
    </div>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!vouchers.length" title="暂无兑换码" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>ID</th><th>前缀</th><th>面额</th><th>有效期至</th><th>状态</th><th>兑换租户</th><th>创建时间</th></tr></thead>
        <tbody>
          <tr v-for="voucher in vouchers" :key="voucher.id">
            <td>#{{ voucher.id }}</td>
            <td><code>{{ voucher.prefix }}…</code></td>
            <td>{{ formatMoney(Number(voucher.amount_cent ?? 0)) }}</td>
            <td>{{ formatDate(voucher.expires_at) }}</td>
            <td><StatusBadge :status="voucher.redeemed_at ? 'REDEEMED' : 'ACTIVE'" :label="voucher.redeemed_at ? '已兑换' : '可兑换'" /></td>
            <td>{{ voucher.redeemed_tenant_id ?? '-' }}</td>
            <td>{{ formatDate(voucher.created_at) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

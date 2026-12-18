<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'

const items = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const onBehalf = ref({ subjectId: '', shopName: '', contactPhone: '' })

async function load() {
  loading.value = true
  error.value = null
  try {
    items.value = (await api.merchantApplications()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function decide(item: Record<string, any>, decision: 'approve' | 'reject') {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    if (decision === 'approve') await api.approveMerchantApplication(Number(item.applicationId), { expectedVersion: Number(item.version) })
    else await api.rejectMerchantApplication(Number(item.applicationId), { expectedVersion: Number(item.version) })
    message.value = `已${decision === 'approve' ? '通过' : '拒绝'}申请 #${item.applicationId}`
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function submitOnBehalf() {
  if (!onBehalf.value.subjectId.trim() || !onBehalf.value.shopName.trim() || !onBehalf.value.contactPhone.trim()) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.onBehalfMerchantApplication({ ...onBehalf.value })
    message.value = '代提交申请成功'
    onBehalf.value = { subjectId: '', shopName: '', contactPhone: '' }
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
    <div><div class="cap">平台运营</div><h1>商家审核</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <section class="panel">
    <h3>代商家提交申请</h3>
    <div class="field-row mt">
      <label class="field"><span>商家主体 ID</span><input v-model="onBehalf.subjectId" /></label>
      <label class="field"><span>店铺名称</span><input v-model="onBehalf.shopName" /></label>
      <label class="field"><span>联系电话</span><input v-model="onBehalf.contactPhone" /></label>
      <button class="btn" :disabled="busy" @click="submitOnBehalf">代提交</button>
    </div>
  </section>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="没有待审核申请" />
  <section v-else class="panel">
    <div class="scroll">
      <table>
        <thead><tr><th>申请</th><th>主体</th><th>店铺</th><th>电话</th><th>状态</th><th>版本</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="item in items" :key="item.applicationId">
            <td>#{{ item.applicationId }}</td>
            <td>{{ item.subjectId }}</td>
            <td>{{ item.shopName }}</td>
            <td>{{ item.contactPhone }}</td>
            <td><StatusBadge :status="item.status" /></td>
            <td>{{ item.version }}</td>
            <td>
              <div class="row">
                <button class="btn ghost" :disabled="busy" @click="decide(item, 'approve')">通过</button>
                <button class="btn ghost" :disabled="busy" @click="decide(item, 'reject')">拒绝</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

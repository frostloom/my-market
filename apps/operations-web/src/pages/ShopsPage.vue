<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'
import { loadShops, selectedShopId, shops } from '../shops'

const members = ref<Array<Record<string, any>>>([])
const loading = ref(false)
const error = ref<unknown>(null)
const subjectId = ref('')
const role = ref('STAFF')
const busy = ref(false)

async function loadMembers() {
  if (!selectedShopId.value) return
  loading.value = true
  error.value = null
  try {
    members.value = (await api.shopMembers(selectedShopId.value)) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function grant() {
  if (!selectedShopId.value || !subjectId.value.trim()) return
  busy.value = true
  error.value = null
  try {
    await api.addShopMember(selectedShopId.value, { subjectId: subjectId.value.trim(), role: role.value })
    subjectId.value = ''
    await loadMembers()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function revoke(subject: string) {
  if (!selectedShopId.value) return
  error.value = null
  try {
    await api.removeShopMember(selectedShopId.value, subject)
    await loadMembers()
  } catch (caught) {
    error.value = caught
  }
}
watch(selectedShopId, loadMembers)
onMounted(async () => {
  try {
    await loadShops(true)
  } catch (caught) {
    error.value = caught
  }
  await loadMembers()
})
</script>

<template>
  <div class="heading">
    <div><div class="cap">商家中心</div><h1>店铺与成员</h1></div>
    <select v-model="selectedShopId" aria-label="店铺">
      <option :value="undefined">选择店铺</option>
      <option v-for="shop in shops" :key="shop.shopId" :value="Number(shop.shopId)">{{ shop.name }} (#{{ shop.shopId }})</option>
    </select>
  </div>
  <ErrorNotice :error="error" />
  <EmptyState v-if="!shops.length" title="还没有店铺" hint="入驻申请获批后会在这里出现。">
    <div class="row"><router-link class="btn" to="/merchant/onboarding">去申请入驻</router-link></div>
  </EmptyState>
  <template v-else>
    <section class="panel">
      <div class="row between">
        <h3>店铺成员</h3>
      </div>
      <div class="field-row mt">
        <label class="field"><span>成员主体 ID</span><input v-model="subjectId" /></label>
        <label class="field"><span>角色</span>
          <select v-model="role"><option value="STAFF">STAFF</option><option value="OWNER">OWNER</option></select>
        </label>
        <button class="btn" :disabled="busy || !subjectId.trim()" @click="grant">添加成员</button>
      </div>
      <LoadingState v-if="loading" />
      <EmptyState v-else-if="!members.length" title="暂无成员" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>主体</th><th>角色</th><th></th></tr></thead>
          <tbody>
            <tr v-for="member in members" :key="member.subjectId">
              <td>{{ member.subjectId }}</td>
              <td><StatusBadge :status="member.role" :label="member.role" /></td>
              <td><button class="btn ghost" @click="revoke(String(member.subjectId))">移除</button></td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api, oidc } from '../api'

const application = ref<Record<string, any> | null>(null)
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const registrationClaims = oidc.session()?.claims ?? {}
const shopName = ref(typeof registrationClaims.shopName === 'string' ? registrationClaims.shopName : '')
const contactPhone = ref(typeof registrationClaims.contactPhone === 'string' ? registrationClaims.contactPhone : '')

async function load() {
  loading.value = true
  error.value = null
  try {
    const result = await api.myMerchantApplications()
    application.value = (result as Record<string, any>) ?? null
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function submit() {
  busy.value = true
  error.value = null
  try {
    await api.createMerchantApplication({ shopName: shopName.value.trim(), contactPhone: contactPhone.value.trim() })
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
    <div><div class="cap">商家中心</div><h1>入驻申请</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <section v-else-if="application" class="panel">
    <div class="row between"><h3>{{ application.shopName }}</h3><StatusBadge :status="application.status" /></div>
    <p>联系电话：{{ application.contactPhone }}</p>
    <small>申请编号 #{{ application.applicationId }} · 版本 {{ application.version }}</small>
  </section>
  <section v-else class="panel">
    <h3>提交入驻申请</h3>
    <div class="field-row mt">
      <label class="field"><span>店铺名称</span><input v-model="shopName" /></label>
      <label class="field"><span>联系电话</span><input v-model="contactPhone" /></label>
      <button class="btn" :disabled="busy || !shopName.trim() || !contactPhone.trim()" @click="submit">提交申请</button>
    </div>
  </section>
</template>

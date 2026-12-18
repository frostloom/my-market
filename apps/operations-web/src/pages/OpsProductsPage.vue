<script setup lang="ts">
import { ref } from 'vue'
import { ErrorNotice } from '@my-market/web-ui'
import { api } from '../api'

const productId = ref<number | null>(null)
const expectedVersion = ref(0)
const decision = ref<'APPROVE' | 'REJECT'>('APPROVE')
const busy = ref(false)
const error = ref<unknown>(null)
const result = ref<Record<string, any> | null>(null)

async function review() {
  if (!productId.value) return
  busy.value = true
  error.value = null
  result.value = null
  try {
    result.value = (await api.reviewProduct(Number(productId.value), {
      decision: decision.value,
      expectedVersion: Number(expectedVersion.value),
    })) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>商品审核</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <section class="panel">
    <p>输入提交审核的商品 ID 与当前版本后执行通过或退回。商品状态与版本可从商家商品列表读取。</p>
    <div class="field-row mt">
      <label class="field"><span>商品 ID</span><input v-model.number="productId" type="number" min="1" /></label>
      <label class="field"><span>期望版本</span><input v-model.number="expectedVersion" type="number" min="0" /></label>
      <label class="field"><span>决定</span>
        <select v-model="decision"><option value="APPROVE">通过</option><option value="REJECT">退回</option></select>
      </label>
      <button class="btn" :disabled="busy || !productId" @click="review">提交审核</button>
    </div>
    <div v-if="result" class="note mt">
      商品 #{{ result.productId }} {{ result.name }} → {{ result.status }}（版本 {{ result.version }}）
    </div>
  </section>
</template>

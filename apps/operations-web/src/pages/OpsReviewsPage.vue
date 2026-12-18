<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'

const items = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const reasons = ref<Record<number, string>>({})

async function load() {
  loading.value = true
  error.value = null
  try {
    items.value = (await api.reviewQueue()) as unknown as Array<Record<string, any>>
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function moderate(review: Record<string, any>, action: 'PUBLISH' | 'REJECT' | 'HIDE') {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.moderateReview(Number(review.reviewId), {
      action,
      reason: reasons.value[Number(review.reviewId)] ?? '',
      expectedVersion: Number(review.version),
    })
    message.value = `评价 #${review.reviewId} 已处理`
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
    <div><div class="cap">平台运营</div><h1>评价审核</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <EmptyState v-else-if="!items.length" title="没有待审核评价" />
  <div v-else class="stack">
    <article v-for="review in items" :key="review.reviewId" class="panel">
      <div class="row between">
        <b>评价 #{{ review.reviewId }} · 店铺 {{ review.shopId }} · {{ review.rating }} 星</b>
        <StatusBadge :status="review.status" />
      </div>
      <p>{{ review.text }}</p>
      <div class="field-row">
        <label class="field"><span>处理说明</span><input v-model="reasons[Number(review.reviewId)]" /></label>
        <div class="row">
          <button class="btn" :disabled="busy" @click="moderate(review, 'PUBLISH')">发布</button>
          <button class="btn ghost" :disabled="busy" @click="moderate(review, 'REJECT')">驳回</button>
          <button class="btn ghost" :disabled="busy" @click="moderate(review, 'HIDE')">隐藏</button>
        </div>
      </div>
    </article>
  </div>
</template>

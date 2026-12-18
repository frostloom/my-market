<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { errorMessage } from '@my-market/web-ui'
import { oidc } from '../api'

const router = useRouter()
const error = ref('')

onMounted(async () => {
  try {
    const returnTo = await oidc.completeLogin(window.location.href)
    await router.replace(returnTo)
  } catch (caught) {
    error.value = errorMessage(caught)
  }
})
</script>

<template>
  <main class="result panel">
    <div v-if="!error" class="note">正在完成登录…</div>
    <template v-else>
      <h1>登录未完成</h1>
      <p class="note error-note">{{ error }}</p>
      <div class="row"><router-link class="btn" to="/signin">重新登录</router-link></div>
    </template>
  </main>
</template>

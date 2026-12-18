<script setup lang="ts">
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { oidc } from '../api'

const route = useRoute()
const router = useRouter()
const reason = computed(() => (route.query.reason === 'timeout' ? '登录已过期，请重新登录。' : ''))
const redirect = computed(() => (typeof route.query.redirect === 'string' && route.query.redirect.startsWith('/') ? route.query.redirect : '/'))
async function login() {
  const url = await oidc.startLogin(redirect.value)
  window.location.assign(url)
}
if (oidc.isAuthenticated()) void router.replace(redirect.value)
</script>

<template>
  <div class="login">
    <section class="art">
      <div class="cap">MY MARKET</div>
      <h2>把商城与<br />AI 服务放进同一处</h2>
      <p>使用 Keycloak 统一身份登录，进入商城、订单、售后与 AI 客服。</p>
    </section>
    <section class="panel">
      <div class="cap">登录</div>
      <h1>进入 My Market</h1>
      <p v-if="reason" class="note warn">{{ reason }}</p>
      <p>登录由 Keycloak 授权码 + PKCE 完成，密码只在统一身份服务中提交。</p>
      <button class="btn" type="button" @click="login">使用 Keycloak 登录</button>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { oidc } from '../api'

const route = useRoute()
const router = useRouter()
const reason = computed(() => (route.query.reason === 'timeout' ? '登录已过期，请重新登录。' : ''))
const redirect = computed(() => (typeof route.query.redirect === 'string' && route.query.redirect.startsWith('/') ? route.query.redirect : '/'))
async function login() {
  window.location.assign(await oidc.startLogin(redirect.value))
}
if (oidc.isAuthenticated()) void router.replace(redirect.value)
</script>

<template>
  <div class="login">
    <section class="art">
      <div class="cap">MY MARKET OPERATIONS</div>
      <h2>商家、运营与<br />AI 管理工作台</h2>
      <p>统一 Keycloak 登录，按角色进入商家中心、平台运营与 AI 管理。</p>
    </section>
    <section class="panel">
      <div class="cap">登录</div>
      <h1>进入工作台</h1>
      <p v-if="reason" class="note warn">{{ reason }}</p>
      <p>登录使用 Keycloak 授权码 + PKCE，平台角色由身份服务与各服务端校验。</p>
      <button class="btn" type="button" @click="login">使用 Keycloak 登录</button>
    </section>
  </div>
</template>

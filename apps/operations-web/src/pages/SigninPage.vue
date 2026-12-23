<script setup lang="ts">
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { oidc, registrationEnabled } from '../api'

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
  <div class="signup-page signin-page role-merchant">
    <header class="signup-topbar">
      <router-link class="signup-logo" to="/">
        <span class="signup-logo-mark">M</span>
        <span>My Market</span>
      </router-link>
    </header>
    <main class="signup-stage">
      <section class="signup-hero">
        <div class="signup-hero-copy">
          <h2>欢迎回来<br />进入商家工作台</h2>
          <p class="signup-hero-sub">登录后进入店铺、商品、订单与售后工作台。</p>
        </div>
        <div class="signup-hero-media">
          <img src="/signup-merchant.jpg" alt="" />
        </div>
      </section>
      <section class="signup-panel signin-panel">
        <h1>进入工作台</h1>
        <p v-if="reason" class="note warn">{{ reason }}</p>
        <p class="signin-lede">使用统一账号进入商家与平台工作台。</p>
        <div class="signin-actions">
          <button class="signup-submit" type="button" @click="login">登录账号</button>
          <router-link v-if="registrationEnabled" class="signin-secondary" to="/signup">注册新账号</router-link>
        </div>
        <p class="signin-note">平台运营账号仅限授权人员，由管理员开通，不开放自助注册。</p>
      </section>
    </main>
  </div>
</template>

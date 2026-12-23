<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { newEventId } from '@my-market/web-telemetry'
import { oidc, registrationEnabled, telemetry } from './api'

const route = useRoute()
const router = useRouter()
const menuOpen = ref(false)
const layout = computed(() => (route.meta.layout === 'plain' ? 'plain' : 'store'))
const signedIn = computed(() => Boolean(route.fullPath) && oidc.isAuthenticated())
const CONSENT_KEY = 'my-market:telemetry-consent'
const storedConsent = typeof localStorage === 'undefined' ? null : localStorage.getItem(CONSENT_KEY)
const consent = ref<boolean | null>(storedConsent === 'true' ? true : storedConsent === 'false' ? false : null)
telemetry.setConsent(consent.value === true)
function chooseConsent(value: boolean) {
  consent.value = value
  try { localStorage.setItem(CONSENT_KEY, String(value)) } catch { /* storage unavailable */ }
  telemetry.setConsent(value)
}
const workspaceLinks = [
  { to: '/', label: '逛商城' },
  { to: '/seckill', label: '限时秒杀' },
  { to: '/cart', label: '购物车' },
  { to: '/orders', label: '订单' },
  { to: '/after-sales', label: '售后' },
  { to: '/coupons', label: '优惠券' },
  { to: '/reviews', label: '评价' },
  { to: '/messages', label: '消息' },
  { to: '/reports', label: '我的举报' },
  { to: '/assistant', label: 'AI 客服' },
  { to: '/workspace', label: 'AI 工作台' },
  { to: '/account', label: '我的' },
]
watch(() => route.fullPath, () => {
  menuOpen.value = false
})
watch(() => route.path, (path) => {
  if (!oidc.isAuthenticated()) return
  telemetry.record('PageViewed', { page_view_id: newEventId('pv'), page_route: path })
}, { immediate: true })
function logout() {
  try { localStorage.removeItem('my-market.assistant.session') } catch { /* storage unavailable */ }
  window.location.assign(oidc.logout())
}
function active(path: string) {
  if (path === '/') return route.path === '/'
  return route.path.startsWith(path)
}
</script>

<template>
  <div v-if="layout === 'store'" class="store">
    <header class="storebar">
      <router-link to="/" class="brand">My Market</router-link>
      <nav class="storelinks desktop">
        <router-link v-for="link in workspaceLinks" :key="link.to" :to="link.to" :class="{ active: active(link.to) }">
          {{ link.label }}
        </router-link>
      </nav>
      <div class="row">
        <button class="btn ghost" type="button" @click="router.push('/assistant')">AI 助手</button>
        <button v-if="signedIn" class="btn ghost" type="button" @click="logout">退出</button>
        <router-link v-if="!signedIn" class="btn" to="/signin">登录</router-link>
        <router-link v-if="!signedIn && registrationEnabled" class="btn ghost" to="/signup">注册</router-link>
      </div>
    </header>
    <div v-if="signedIn && consent === null" class="panel consent" role="region" aria-label="统计偏好">
      <span>允许收集浏览与点击统计，用于改进商品与客服体验；记录不含文本与联系方式。</span>
      <div class="row">
        <button class="btn" type="button" @click="chooseConsent(true)">允许统计</button>
        <button class="btn ghost" type="button" @click="chooseConsent(false)">暂不统计</button>
      </div>
    </div>
    <main>
      <router-view />
    </main>
    <footer class="foot">
      <div class="brand">My Market</div>
      <small>商城、AI 权益与客服统一入口</small>
    </footer>
  </div>
  <div v-else>
    <router-view />
  </div>
</template>

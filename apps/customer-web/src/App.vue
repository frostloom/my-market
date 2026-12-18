<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { oidc } from './api'

const route = useRoute()
const router = useRouter()
const menuOpen = ref(false)
const layout = computed(() => (route.meta.layout === 'plain' ? 'plain' : 'store'))
const signedIn = computed(() => Boolean(route.fullPath) && oidc.isAuthenticated())
const workspaceLinks = [
  { to: '/', label: '逛商城' },
  { to: '/cart', label: '购物车' },
  { to: '/orders', label: '订单' },
  { to: '/after-sales', label: '售后' },
  { to: '/coupons', label: '优惠券' },
  { to: '/reviews', label: '评价' },
  { to: '/messages', label: '消息' },
  { to: '/assistant', label: 'AI 客服' },
  { to: '/workspace', label: 'AI 工作台' },
]
watch(() => route.fullPath, () => {
  menuOpen.value = false
})
function logout() {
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
        <router-link v-else class="btn" to="/signin">登录</router-link>
      </div>
    </header>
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

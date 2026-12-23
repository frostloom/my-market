<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { oidc, registrationEnabled } from '../api'

const route = useRoute()
const router = useRouter()
const customerWebUrl = (import.meta.env.VITE_CUSTOMER_WEB_URL || 'http://127.0.0.1:5273').replace(/\/$/, '')
const role = ref<'buyer' | 'merchant'>(route.query.role === 'buyer' ? 'buyer' : 'merchant')
const copy = computed(() => (role.value === 'merchant'
  ? {
      title: '注册商家账号',
      line1: '轻松开店',
      line2: '生意尽在掌握',
      subline: '从店铺入驻到订单履约，一个工作台全部完成。',
      image: '/signup-merchant.jpg',
      submit: '立即注册商家账号',
      benefits: [
        { title: '店铺入驻', text: '提交店铺资料并查看审核进度' },
        { title: '商品与订单', text: '统一管理商品、库存和订单履约' },
        { title: '经营工作台', text: '处理售后并与买家沟通' },
      ],
    }
  : {
      title: '注册买家账号',
      line1: '好物与 AI 权益',
      line2: '一站式购齐',
      subline: '从日常好物到智能服务，一个账号轻松搞定。',
      image: '/signup-buyer.jpg',
      submit: '立即注册买家账号',
      benefits: [
        { title: '商城购物', text: '浏览商品、加入购物车并完成下单' },
        { title: '订单与售后', text: '查看订单进度并提交售后申请' },
        { title: 'AI 客服', text: '通过 AI 对话获得商品与服务帮助' },
      ],
    }))

function chooseRole(next: 'buyer' | 'merchant') {
  role.value = next
}

async function login() {
  window.location.assign(await oidc.startLogin('/'))
}

async function submit() {
  if (role.value === 'merchant') {
    window.location.assign(await oidc.startRegistration('/merchant/onboarding'))
    return
  }
  window.location.assign(`${customerWebUrl}/signup?role=buyer&autostart=1`)
}

if (oidc.isAuthenticated()) void router.replace('/')
onMounted(() => {
  if (oidc.isAuthenticated() || !registrationEnabled || route.query.autostart !== '1') return
  if (role.value === 'merchant') void submit()
  else window.location.assign(`${customerWebUrl}/signup?role=buyer&autostart=1`)
})
</script>

<template>
  <div class="signup-page" :class="`role-${role}`">
    <header class="signup-topbar">
      <router-link class="signup-logo" to="/">
        <span class="signup-logo-mark">M</span>
        <span>My Market</span>
      </router-link>
      <button class="signup-top-login" type="button" @click="login">登录</button>
    </header>
    <main class="signup-stage">
      <section class="signup-hero">
        <div class="signup-hero-copy">
          <h2>{{ copy.line1 }}<br />{{ copy.line2 }}</h2>
          <p class="signup-hero-sub">{{ copy.subline }}</p>
        </div>
        <div class="signup-hero-media">
          <img :src="copy.image" alt="" />
        </div>
      </section>
      <section class="signup-panel">
        <h1>{{ copy.title }}</h1>
        <p v-if="!registrationEnabled" class="note warn">当前环境未开放自助注册，请联系管理员开通账号。</p>
        <template v-else>
          <div class="signup-role-tabs" role="tablist" aria-label="账号类型">
            <button
              class="signup-role-tab"
              :class="{ active: role === 'buyer' }"
              type="button"
              role="tab"
              :aria-selected="role === 'buyer'"
              @click="chooseRole('buyer')"
            >
              <span class="signup-role-icon" aria-hidden="true">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                  <path d="M5 8h14l-1 12H6L5 8Z" />
                  <path d="M9 8V6a3 3 0 0 1 6 0v2" />
                </svg>
              </span>
              <span>买家</span>
            </button>
            <button
              class="signup-role-tab"
              :class="{ active: role === 'merchant' }"
              type="button"
              role="tab"
              :aria-selected="role === 'merchant'"
              @click="chooseRole('merchant')"
            >
              <span class="signup-role-icon" aria-hidden="true">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                  <path d="M4 9h16l-1.2 11H5.2L4 9Z" />
                  <path d="M4 9l2-4h12l2 4" />
                  <path d="M9 20v-5h6v5" />
                </svg>
              </span>
              <span>商家</span>
            </button>
          </div>
          <ul class="signup-benefits">
            <li v-for="item in copy.benefits" :key="item.title">
              <span class="signup-benefit-icon" aria-hidden="true">
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2">
                  <path d="m5 12.5 4.2 4.2L19 7" />
                </svg>
              </span>
              <span>
                <strong>{{ item.title }}</strong>
                <small>{{ item.text }}</small>
              </span>
            </li>
          </ul>
          <button class="signup-submit" type="button" @click="submit">{{ copy.submit }}</button>
        </template>
        <p class="signup-panel-foot">已有账号？<button type="button" @click="login">登录</button></p>
      </section>
    </main>
  </div>
</template>

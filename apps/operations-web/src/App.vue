<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { oidc } from './api'

const route = useRoute()
const layout = computed(() => (route.meta.layout === 'plain' ? 'plain' : 'office'))
const allSections = [
  {
    title: '商家中心',
    roles: ['customer', 'merchant-user', 'merchant-owner', 'admin'],
    links: [
      ['/merchant/onboarding', '入驻申请'],
      ['/merchant/shops', '店铺与成员'],
      ['/merchant/overview', '经营概览'],
      ['/merchant/products', '商品与价格'],
      ['/merchant/inventory', '库存与流水'],
      ['/merchant/orders', '订单与发货'],
      ['/merchant/after-sales', '售后处理'],
      ['/merchant/reviews', '店铺评价'],
      ['/merchant/messages', '买家消息'],
    ],
  },
  {
    title: '平台运营',
    roles: ['platform-operator', 'admin'],
    links: [
      ['/ops/applications', '商家审核'],
      ['/ops/products', '商品与品类'],
      ['/ops/reviews', '评价审核'],
      ['/ops/reports', '举报治理'],
      ['/ops/after-sales', '售后仲裁'],
      ['/ops/fulfillment', '履约队列'],
      ['/ops/seckill', '秒杀运营'],
      ['/ops/coupons', '优惠券运营'],
      ['/ops/columns', '栏目编排'],
      ['/ops/analytics', '经营分析'],
    ],
  },
  {
    title: 'AI 管理',
    roles: ['platform-operator', 'admin'],
    links: [
      ['/ai-admin/overview', '网关总览'],
      ['/ai-admin/sales', '销售统计'],
      ['/ai-admin/bills', '账单'],
      ['/ai-admin/vouchers', '兑换码'],
      ['/ai-admin/plans', '套餐管理'],
      ['/ai-admin/models', '模型与定价'],
      ['/ai-admin/channels', '渠道与熔断'],
      ['/ai-admin/providers', '熔断提供方'],
      ['/ai-admin/subscription', '订阅入账'],
      ['/ai-admin/topups', '入账流水'],
      ['/ai-admin/recharge-orders', '充值订单'],
      ['/ai-admin/audit', '客服审计'],
      ['/ai-admin/agent-events', 'Agent 台账'],
      ['/ai-admin/customer-service', '客服配置'],
      ['/ai-admin/reconcile', '对账检查'],
      ['/ai-admin/health', '服务健康'],
      ['/ai-admin/assistant', '运营助手'],
      ['/ai-admin/actions', '动作干预'],
      ['/ai-admin/a2a-metrics', '灰度对比'],
      ['/ai-admin/knowledge', '运行时知识库'],
    ],
  },
]
const roles = computed(() => oidc.roles())
const sections = computed(() =>
  allSections.filter((section) => section.roles.some((role) => roles.value.includes(role))),
)
function logout() {
  window.location.assign(oidc.logout())
}
</script>

<template>
  <div v-if="layout === 'office'" class="office">
    <aside>
      <div class="brand">My Market</div>
      <template v-for="section in sections" :key="section.title">
        <div class="cap">{{ section.title }}</div>
        <router-link
          v-for="entry in section.links"
          :key="entry[0]"
          :to="entry[0]"
          :class="{ on: route.path === entry[0] }"
        >
          {{ entry[1] }}
        </router-link>
      </template>
      <div class="cap">账号</div>
      <button class="nav-link" type="button" @click="logout">退出登录</button>
    </aside>
    <div>
      <header class="barTop">
        <div class="cap" style="margin:0">运营与商家工作台</div>
        <div class="row">
          <small>{{ oidc.session()?.subject ?? '' }}</small>
          <small>{{ oidc.roles().join(' · ') || 'customer' }}</small>
        </div>
      </header>
      <main class="content">
        <router-view />
      </main>
    </div>
  </div>
  <div v-else><router-view /></div>
</template>

import { createRouter, createWebHistory } from 'vue-router'
import { oidc } from './api'
import SigninPage from './pages/SigninPage.vue'
import CallbackPage from './pages/CallbackPage.vue'
import PageHome from './pages/PageHome.vue'
import OnboardingPage from './pages/OnboardingPage.vue'
import ShopsPage from './pages/ShopsPage.vue'
import MerchantProductsPage from './pages/MerchantProductsPage.vue'
import MerchantInventoryPage from './pages/MerchantInventoryPage.vue'
import MerchantOverviewPage from './pages/MerchantOverviewPage.vue'
import MerchantOrdersPage from './pages/MerchantOrdersPage.vue'
import MerchantAfterSalesPage from './pages/MerchantAfterSalesPage.vue'
import MerchantReviewsPage from './pages/MerchantReviewsPage.vue'
import MerchantMessagesPage from './pages/MerchantMessagesPage.vue'
import OpsApplicationsPage from './pages/OpsApplicationsPage.vue'
import OpsProductsPage from './pages/OpsProductsPage.vue'
import OpsReviewsPage from './pages/OpsReviewsPage.vue'
import OpsReportsPage from './pages/OpsReportsPage.vue'
import OpsAfterSalesPage from './pages/OpsAfterSalesPage.vue'
import OpsFulfillmentPage from './pages/OpsFulfillmentPage.vue'
import OpsSeckillPage from './pages/OpsSeckillPage.vue'
import OpsAnalyticsPage from './pages/OpsAnalyticsPage.vue'
import OpsCouponsPage from './pages/OpsCouponsPage.vue'
import OpsColumnsPage from './pages/OpsColumnsPage.vue'
import AdminResourcePage from './pages/AdminResourcePage.vue'
import AdminAssistantPage from './pages/AdminAssistantPage.vue'
import AdminInterventionPage from './pages/AdminInterventionPage.vue'
import AdminA2AMetricsPage from './pages/AdminA2AMetricsPage.vue'
import AdminKnowledgePage from './pages/AdminKnowledgePage.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/signin', component: SigninPage, meta: { public: true, layout: 'plain' } },
    { path: '/auth/callback', component: CallbackPage, meta: { public: true, layout: 'plain' } },
    { path: '/forbidden', component: PageHome, props: { kind: 'forbidden' }, meta: { layout: 'plain' } },
    { path: '/not-found', component: PageHome, props: { kind: 'notFound' }, meta: { public: true, layout: 'plain' } },
    { path: '/', redirect: '/merchant/shops' },
    { path: '/merchant/onboarding', component: OnboardingPage },
    { path: '/merchant/shops', component: ShopsPage },
    { path: '/merchant/overview', component: MerchantOverviewPage },
    { path: '/merchant/products', component: MerchantProductsPage },
    { path: '/merchant/inventory', component: MerchantInventoryPage },
    { path: '/merchant/orders', component: MerchantOrdersPage },
    { path: '/merchant/after-sales', component: MerchantAfterSalesPage },
    { path: '/merchant/reviews', component: MerchantReviewsPage },
    { path: '/merchant/messages', component: MerchantMessagesPage },
    { path: '/ops/applications', component: OpsApplicationsPage },
    { path: '/ops/products', component: OpsProductsPage },
    { path: '/ops/reviews', component: OpsReviewsPage },
    { path: '/ops/reports', component: OpsReportsPage },
    { path: '/ops/after-sales', component: OpsAfterSalesPage },
    { path: '/ops/fulfillment', component: OpsFulfillmentPage },
    { path: '/ops/seckill', component: OpsSeckillPage },
    { path: '/ops/analytics', component: OpsAnalyticsPage },
    { path: '/ops/coupons', component: OpsCouponsPage },
    { path: '/ops/columns', component: OpsColumnsPage },
    {
      path: '/ai-admin/overview',
      component: AdminResourcePage,
      props: { title: '网关总览', endpoint: '/overview' },
    },
    {
      path: '/ai-admin/sales',
      component: AdminResourcePage,
      props: { title: '销售统计', endpoint: '/sales' },
    },
    {
      path: '/ai-admin/bills',
      component: AdminResourcePage,
      props: { title: '账单', endpoint: '/bills' },
    },
    {
      path: '/ai-admin/vouchers',
      component: AdminResourcePage,
      props: { title: '兑换码', endpoint: '/vouchers', postPath: '/vouchers' },
    },
    {
      path: '/ai-admin/plans',
      component: AdminResourcePage,
      props: { title: '套餐管理', endpoint: '/plans', postPath: '/plans' },
    },
    {
      path: '/ai-admin/models',
      component: AdminResourcePage,
      props: { title: '模型与定价', endpoint: '/models', postPath: '/models' },
    },
    {
      path: '/ai-admin/channels',
      component: AdminResourcePage,
      props: { title: '渠道与熔断', endpoint: '/channels', postPath: '/channels' },
    },
    {
      path: '/ai-admin/audit',
      component: AdminResourcePage,
      props: { title: '客服审计', endpoint: '/audit' },
    },
    {
      path: '/ai-admin/agent-events',
      component: AdminResourcePage,
      props: { title: 'Agent 事件台账', endpoint: '/agent-events' },
    },
    {
      path: '/ai-admin/customer-service',
      component: AdminResourcePage,
      props: { title: 'AI 客服配置', endpoint: '/customer-service', postPath: '/customer-service' },
    },
    {
      path: '/ai-admin/reconcile',
      component: AdminResourcePage,
      props: { title: '对账检查', endpoint: '/reconcile-check' },
    },
    {
      path: '/ai-admin/health',
      component: AdminResourcePage,
      props: { title: '服务健康', endpoint: '/health' },
    },
    { path: '/ai-admin/assistant', component: AdminAssistantPage },
    { path: '/ai-admin/actions', component: AdminInterventionPage },
    { path: '/ai-admin/a2a-metrics', component: AdminA2AMetricsPage },
    { path: '/ai-admin/knowledge', component: AdminKnowledgePage },
    { path: '/:pathMatch(.*)*', redirect: '/not-found' },
  ],
})

router.beforeEach((to) => {
  if (to.meta.public) return true
  if (!oidc.isAuthenticated()) {
    return { path: '/signin', query: { redirect: to.fullPath } }
  }
  return true
})

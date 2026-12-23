import { createRouter, createWebHistory } from 'vue-router'
import { oidc } from './api'
import SigninPage from './pages/SigninPage.vue'
import SignupPage from './pages/SignupPage.vue'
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
import AdminModelsPage from './pages/AdminModelsPage.vue'
import AdminChannelsPage from './pages/AdminChannelsPage.vue'
import AdminCustomerServicePage from './pages/AdminCustomerServicePage.vue'
import AdminVouchersPage from './pages/AdminVouchersPage.vue'
import AdminPlansPage from './pages/AdminPlansPage.vue'

const MERCHANT_ROLES = ['customer', 'merchant-user', 'merchant-owner', 'admin']
const OPS_ROLES = ['platform-operator', 'admin']

function landingFor(roles: string[]): string {
  if (roles.includes('admin') || roles.includes('platform-operator')) return '/ops/applications'
  if (roles.includes('merchant-user') || roles.includes('merchant-owner')) return '/merchant/shops'
  if (roles.includes('customer')) return '/merchant/onboarding'
  return '/forbidden'
}

function routeRoles(meta: { roles?: string[] }): string[] | undefined {
  return meta.roles
}

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/signin', component: SigninPage, meta: { public: true, layout: 'plain' } },
    { path: '/signup', component: SignupPage, meta: { public: true, layout: 'plain' } },
    { path: '/auth/callback', component: CallbackPage, meta: { public: true, layout: 'plain' } },
    { path: '/forbidden', component: PageHome, props: { kind: 'forbidden' }, meta: { layout: 'plain' } },
    { path: '/not-found', component: PageHome, props: { kind: 'notFound' }, meta: { public: true, layout: 'plain' } },
    { path: '/', redirect: () => landingFor(oidc.roles()) },
    { path: '/merchant/onboarding', component: OnboardingPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/shops', component: ShopsPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/overview', component: MerchantOverviewPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/products', component: MerchantProductsPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/inventory', component: MerchantInventoryPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/orders', component: MerchantOrdersPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/after-sales', component: MerchantAfterSalesPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/reviews', component: MerchantReviewsPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/merchant/messages', component: MerchantMessagesPage, meta: { roles: MERCHANT_ROLES } },
    { path: '/ops/applications', component: OpsApplicationsPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/products', component: OpsProductsPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/reviews', component: OpsReviewsPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/reports', component: OpsReportsPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/after-sales', component: OpsAfterSalesPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/fulfillment', component: OpsFulfillmentPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/seckill', component: OpsSeckillPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/analytics', component: OpsAnalyticsPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/coupons', component: OpsCouponsPage, meta: { roles: OPS_ROLES } },
    { path: '/ops/columns', component: OpsColumnsPage, meta: { roles: OPS_ROLES } },
    {
      path: '/ai-admin/overview',
      component: AdminResourcePage,
      props: { title: '网关总览', endpoint: '/overview' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/sales',
      component: AdminResourcePage,
      props: { title: '销售统计', endpoint: '/sales' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/bills',
      component: AdminResourcePage,
      props: { title: '账单', endpoint: '/bills' },
      meta: { roles: OPS_ROLES },
    },
    { path: '/ai-admin/vouchers', component: AdminVouchersPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/plans', component: AdminPlansPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/models', component: AdminModelsPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/channels', component: AdminChannelsPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/audit', component: AdminResourcePage, props: { title: '客服审计', endpoint: '/audit' }, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/agent-events', component: AdminResourcePage, props: { title: 'Agent 事件台账', endpoint: '/agent-events' }, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/customer-service', component: AdminCustomerServicePage, meta: { roles: OPS_ROLES } },
    {
      path: '/ai-admin/providers',
      component: AdminResourcePage,
      props: { title: '熔断提供方', endpoint: '/providers' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/subscription',
      component: AdminResourcePage,
      props: { title: '订阅入账', endpoint: '/subscription' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/topups',
      component: AdminResourcePage,
      props: { title: '入账流水', endpoint: '/topups' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/recharge-orders',
      component: AdminResourcePage,
      props: { title: '充值订单', endpoint: '/recharge-orders' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/reconcile',
      component: AdminResourcePage,
      props: { title: '对账检查', endpoint: '/reconcile-check' },
      meta: { roles: OPS_ROLES },
    },
    {
      path: '/ai-admin/health',
      component: AdminResourcePage,
      props: { title: '服务健康', endpoint: '/health' },
      meta: { roles: OPS_ROLES },
    },
    { path: '/ai-admin/assistant', component: AdminAssistantPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/actions', component: AdminInterventionPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/a2a-metrics', component: AdminA2AMetricsPage, meta: { roles: OPS_ROLES } },
    { path: '/ai-admin/knowledge', component: AdminKnowledgePage, meta: { roles: OPS_ROLES } },
    { path: '/:pathMatch(.*)*', redirect: '/not-found' },
  ],
})

router.beforeEach((to) => {
  if (to.meta.public) return true
  if (!oidc.isAuthenticated()) {
    return { path: '/signin', query: { redirect: to.fullPath } }
  }
  const allowed = routeRoles(to.meta as { roles?: string[] })
  if (allowed && !oidc.roles().some((role) => allowed.includes(role))) {
    return { path: '/forbidden', query: { redirect: to.fullPath } }
  }
  return true
})

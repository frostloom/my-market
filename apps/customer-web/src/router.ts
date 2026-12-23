import { createRouter, createWebHistory } from 'vue-router'
import { oidc } from './api'
import App from './App.vue'
import SigninPage from './pages/SigninPage.vue'
import SignupPage from './pages/SignupPage.vue'
import CallbackPage from './pages/CallbackPage.vue'
import HomePage from './pages/HomePage.vue'
import ProductPage from './pages/ProductPage.vue'
import CartPage from './pages/CartPage.vue'
import CheckoutPage from './pages/CheckoutPage.vue'
import OrdersPage from './pages/OrdersPage.vue'
import OrderDetailPage from './pages/OrderDetailPage.vue'
import OrderTrackingPage from './pages/OrderTrackingPage.vue'
import AfterSalesPage from './pages/AfterSalesPage.vue'
import AfterSaleDetailPage from './pages/AfterSaleDetailPage.vue'
import ReportsPage from './pages/ReportsPage.vue'
import SeckillPage from './pages/SeckillPage.vue'
import CouponsPage from './pages/CouponsPage.vue'
import ReviewsPage from './pages/ReviewsPage.vue'
import MessagesPage from './pages/MessagesPage.vue'
import AssistantPage from './pages/AssistantPage.vue'
import WorkspacePage from './pages/WorkspacePage.vue'
import AccountPage from './pages/AccountPage.vue'
import PageHome from './pages/PageHome.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/signin', component: SigninPage, meta: { public: true, layout: 'plain' } },
    { path: '/signup', component: SignupPage, meta: { public: true, layout: 'plain' } },
    { path: '/auth/callback', component: CallbackPage, meta: { public: true, layout: 'plain' } },
    { path: '/forbidden', component: PageHome, props: { kind: 'forbidden' }, meta: { layout: 'plain' } },
    { path: '/not-found', component: PageHome, props: { kind: 'notFound' }, meta: { public: true, layout: 'plain' } },
    { path: '/', component: HomePage },
    { path: '/products/:productId', component: ProductPage },
    { path: '/cart', component: CartPage },
    { path: '/checkout', component: CheckoutPage },
    { path: '/orders', component: OrdersPage },
    { path: '/orders/:orderId', component: OrderDetailPage },
    { path: '/orders/:orderId/track', component: OrderTrackingPage },
    { path: '/after-sales', component: AfterSalesPage },
    { path: '/after-sales/:requestId', component: AfterSaleDetailPage },
    { path: '/reports', component: ReportsPage },
    { path: '/seckill', component: SeckillPage },
    { path: '/coupons', component: CouponsPage },
    { path: '/reviews', component: ReviewsPage },
    { path: '/messages', component: MessagesPage },
    { path: '/assistant', component: AssistantPage },
    { path: '/workspace', component: WorkspacePage },
    { path: '/account', component: AccountPage },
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

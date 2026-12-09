<script setup lang="ts">
import { computed, ref } from 'vue'
import { ApiClient } from './shared/api'
import CatalogPage from './catalog/CatalogPage.vue'
import CheckoutFlow from './checkout/CheckoutFlow.vue'
import OrdersPage from './orders/OrdersPage.vue'
import WelfarePage from './welfare/WelfarePage.vue'
import ReviewsPage from './reviews/ReviewsPage.vue'
import MessagingPage from './messaging/MessagingPage.vue'

/**
 * The customer app's routes.
 *
 * <p>No router dependency: the app is four screens and a hash, and adding
 * vue-router to switch between four components would be a dependency the
 * bundle carries forever for a feature the browser already has. A hash keeps
 * the back button working, which is the one behaviour a hand-rolled switch
 * usually loses.
 *
 * <p>The operation id is minted once per page load and shared by every screen:
 * it is the server's idempotency key for a checkout, and a reload is a new
 * intent rather than a retry of the old one.
 */
const props = defineProps<{ api?: ApiClient }>()

const api = props.api ?? new ApiClient(import.meta.env.VITE_API_BASE_URL ?? '')
const operationId = crypto.randomUUID()

type Route = 'catalog' | 'checkout' | 'orders' | 'welfare' | 'reviews' | 'messaging'

const ROUTES: { id: Route; label: string }[] = [
  { id: 'catalog', label: '商品' },
  { id: 'checkout', label: '结算' },
  { id: 'orders', label: '订单' },
  { id: 'welfare', label: '优惠券' },
  { id: 'reviews', label: '评价' },
  { id: 'messaging', label: '沟通' },
]

function routeFromHash(): Route {
  const raw = window.location.hash.replace(/^#\/?/, '')
  return (ROUTES.find((r) => r.id === raw)?.id ?? 'catalog') as Route
}

const route = ref<Route>(routeFromHash())

window.addEventListener('hashchange', () => {
  route.value = routeFromHash()
})

function go(next: Route) {
  window.location.hash = `#/${next}`
  route.value = next
}

const current = computed(() => route.value)
</script>

<template>
  <nav class="tabs">
    <button
      v-for="item in ROUTES"
      :key="item.id"
      type="button"
      :data-test="`nav-${item.id}`"
      :aria-current="current === item.id ? 'page' : undefined"
      @click="go(item.id)"
    >
      {{ item.label }}
    </button>
  </nav>

  <CatalogPage v-if="current === 'catalog'" :api="api" />
  <CheckoutFlow v-else-if="current === 'checkout'" :api="api" :operation-id="() => operationId" />
  <OrdersPage v-else-if="current === 'orders'" :api="api" :operation-id="() => operationId" />
  <WelfarePage v-else-if="current === 'welfare'" :api="api" />
  <ReviewsPage v-else-if="current === 'reviews'" :api="api" />
  <MessagingPage v-else :api="api" />
</template>

<style scoped>
.tabs {
  display: flex;
  gap: 0.5rem;
  justify-content: center;
  padding: 1rem;
  border-bottom: 1px solid #eee;
}

.tabs button[aria-current='page'] {
  font-weight: 600;
  text-decoration: underline;
}
</style>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { OperationsApi } from './shared/api'
import MerchantConsole from './merchant/MerchantConsole.vue'
import AnalyticsPage from './analytics/AnalyticsPage.vue'
import ModerationQueue from './reviews/ModerationQueue.vue'
import ReportQueue from './reports/ReportQueue.vue'
import FulfillmentQueue from './fulfillment/FulfillmentQueue.vue'
import SeckillCampaigns from './seckill/SeckillCampaigns.vue'

/**
 * The operations app's routes.
 *
 * <p>A hash and a component per screen, for the same reason the customer app
 * has no router: the browser already routes, and a dependency that exists to
 * switch between a handful of components is a dependency the bundle carries
 * forever.
 */
const props = defineProps<{ api?: OperationsApi }>()

const api = props.api ?? new OperationsApi(import.meta.env.VITE_API_BASE_URL ?? '')

type Route = 'merchant' | 'analytics' | 'moderation' | 'reports' | 'fulfillment' | 'seckill'

const ROUTES: { id: Route; label: string }[] = [
  { id: 'merchant', label: '商家与商品' },
  { id: 'analytics', label: '经营分析' },
  { id: 'moderation', label: '评价审核' },
  { id: 'reports', label: '举报治理' },
  { id: 'fulfillment', label: '履约队列' },
  { id: 'seckill', label: '秒杀运营' },
]

function routeFromHash(): Route {
  const raw = window.location.hash.replace(/^#\/?/, '')
  return (ROUTES.find((r) => r.id === raw)?.id ?? 'merchant') as Route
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

  <MerchantConsole v-if="current === 'merchant'" :api="api" />
  <AnalyticsPage v-else-if="current === 'analytics'" :api="api" />
  <ModerationQueue v-else-if="current === 'moderation'" :api="api" />
  <ReportQueue v-else-if="current === 'reports'" :api="api" />
  <FulfillmentQueue v-else-if="current === 'fulfillment'" :api="api" />
  <SeckillCampaigns v-else :api="api" />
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

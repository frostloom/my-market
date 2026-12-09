<script setup lang="ts">
import { computed, ref } from 'vue'
import { OperationsApi } from './shared/api'
import MerchantConsole from './merchant/MerchantConsole.vue'
import AnalyticsPage from './analytics/AnalyticsPage.vue'
import ModerationQueue from './reviews/ModerationQueue.vue'
import ReportQueue from './reports/ReportQueue.vue'
import FulfillmentQueue from './fulfillment/FulfillmentQueue.vue'
import SeckillCampaigns from './seckill/SeckillCampaigns.vue'
import DisputeQueue from './disputes/DisputeQueue.vue'

/**
 * The operations console.
 *
 * <p>The shell follows the marketplace the console runs: a brand bar, one row
 * of navigation across the top, and the workspace on a light grey page in white
 * cards. An operator moves between this console and the storefront all day, so
 * the two read as one product rather than two tools.
 *
 * <p>The hash is the route: the browser already has a router, and a dependency
 * that switches between six components would be a dependency the bundle carries
 * forever.
 */
const props = defineProps<{ api?: OperationsApi }>()

const api = props.api ?? new OperationsApi(import.meta.env.VITE_API_BASE_URL ?? '')

type Route =
  | 'merchant'
  | 'analytics'
  | 'moderation'
  | 'reports'
  | 'fulfillment'
  | 'seckill'
  | 'disputes'

const GROUPS: { label: string; items: { id: Route; label: string }[] }[] = [
  {
    label: '经营',
    items: [
      { id: 'analytics', label: '经营分析' },
      { id: 'merchant', label: '商家与商品' },
      { id: 'seckill', label: '秒杀运营' },
    ],
  },
  {
    label: '治理',
    items: [
      { id: 'reports', label: '举报治理' },
      { id: 'moderation', label: '评价审核' },
      { id: 'disputes', label: '售后仲裁' },
      { id: 'fulfillment', label: '履约队列' },
    ],
  },
]

const ROUTES = GROUPS.flatMap((group) => group.items)

function routeFromHash(): Route {
  const raw = window.location.hash.replace(/^#\/?/, '')
  return (ROUTES.find((r) => r.id === raw)?.id ?? 'analytics') as Route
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
const title = computed(() => ROUTES.find((r) => r.id === current.value)?.label ?? '')
const group = computed(
  () => GROUPS.find((g) => g.items.some((item) => item.id === current.value))?.label ?? '',
)
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="topbar__inner">
        <div class="brand">
          <span class="brand__mark" aria-hidden="true">市</span>
          <span class="brand__text">
            <span class="brand__name">运营台</span>
            <span class="brand__tag">平台运营 · 内部系统</span>
          </span>
        </div>

        <nav class="tabs" aria-label="主导航">
          <div v-for="section in GROUPS" :key="section.label" class="tabs__group">
            <span class="tabs__label">{{ section.label }}</span>
            <button
              v-for="item in section.items"
              :key="item.id"
              type="button"
              class="tabs__item"
              :class="{ 'is-current': current === item.id }"
              :data-test="`nav-${item.id}`"
              :aria-current="current === item.id ? 'page' : undefined"
              @click="go(item.id)"
            >
              {{ item.label }}
            </button>
          </div>
        </nav>
      </div>
    </header>

    <main class="workspace">
      <div class="workspace__crumb">
        <span>{{ group }}</span>
        <span class="workspace__sep" aria-hidden="true">/</span>
        <span class="workspace__here">{{ title }}</span>
      </div>
      <div class="workspace__body">
        <AnalyticsPage v-if="current === 'analytics'" :api="api" />
        <MerchantConsole v-else-if="current === 'merchant'" :api="api" />
        <SeckillCampaigns v-else-if="current === 'seckill'" :api="api" />
        <ReportQueue v-else-if="current === 'reports'" :api="api" />
        <ModerationQueue v-else-if="current === 'moderation'" :api="api" />
        <DisputeQueue v-else-if="current === 'disputes'" :api="api" />
        <FulfillmentQueue v-else :api="api" />
      </div>
    </main>
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
}

/* ---- brand bar: white, one hairline under it ---- */

.topbar {
  position: sticky;
  top: 0;
  z-index: 10;
  border-bottom: 1px solid var(--rule);
  background: var(--surface);
}

.topbar__inner {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 1.5rem 2.5rem;
  max-width: 1240px;
  margin: 0 auto;
  padding: 0.9rem 1.5rem;
}

.brand {
  display: flex;
  align-items: center;
  gap: 0.65rem;
}

.brand__mark {
  display: grid;
  place-items: center;
  width: 38px;
  height: 38px;
  border-radius: 10px;
  background: var(--brand);
  color: #fff;
  font-size: 19px;
  font-weight: 700;
}

.brand__text {
  display: grid;
  line-height: 1.25;
}

.brand__name {
  font-size: 17px;
  font-weight: 700;
  color: var(--ink);
}

.brand__tag {
  color: var(--ink-3);
  font-size: 11.5px;
}

/* ---- tabs: the marketplace's horizontal nav ---- */

.tabs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.25rem 1.5rem;
}

.tabs__group {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.15rem;
}

.tabs__label {
  margin-right: 0.35rem;
  color: var(--ink-3);
  font-size: 12px;
}

.tabs__item {
  position: relative;
  height: 36px;
  padding: 0 0.65rem;
  border: none;
  background: transparent;
  color: var(--ink-2);
  font-size: 14px;
}

.tabs__item:hover:not(.is-current) {
  border-color: transparent;
  background: var(--brand-soft);
  color: var(--brand);
}

.tabs__item.is-current {
  color: var(--brand);
  font-weight: 600;
}

.tabs__item.is-current::after {
  content: '';
  position: absolute;
  left: 0.65rem;
  right: 0.65rem;
  bottom: 0;
  height: 2px;
  border-radius: 2px;
  background: var(--brand);
}

/* ---- workspace ---- */

.workspace {
  max-width: 1240px;
  margin: 0 auto;
  padding: 1.1rem 1.5rem 3rem;
}

.workspace__crumb {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  margin-bottom: 0.9rem;
  color: var(--ink-3);
  font-size: 12.5px;
}

.workspace__here {
  color: var(--ink);
  font-weight: 600;
}

.workspace__body {
  min-width: 0;
}

@media (max-width: 860px) {
  .topbar__inner {
    gap: 0.75rem;
    padding: 0.75rem 1rem;
  }

  .tabs {
    gap: 0.25rem 0.75rem;
  }

  .tabs__label {
    display: none;
  }

  .workspace {
    padding: 0.9rem 1rem 2.5rem;
  }
}
</style>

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
 * The operations console.
 *
 * <p>One rail, one workspace. The rail groups the screens by what an operator is
 * doing — running the market, or answering what the market produced — because
 * that is the difference between a decision about a seller and a decision about
 * a case. The hash is the route: the browser already has a router, and a
 * dependency that switches between six components would be a dependency the
 * bundle carries forever.
 */
const props = defineProps<{ api?: OperationsApi }>()

const api = props.api ?? new OperationsApi(import.meta.env.VITE_API_BASE_URL ?? '')

type Route = 'merchant' | 'analytics' | 'moderation' | 'reports' | 'fulfillment' | 'seckill'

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
</script>

<template>
  <div class="shell">
    <aside class="rail">
      <div class="brand">
        <span class="brand__mark" aria-hidden="true">市</span>
        <span class="brand__name">运营台</span>
      </div>

      <nav aria-label="主导航">
        <div v-for="group in GROUPS" :key="group.label" class="rail__group">
          <p class="rail__label">{{ group.label }}</p>
          <button
            v-for="item in group.items"
            :key="item.id"
            type="button"
            class="rail__item"
            :class="{ 'is-current': current === item.id }"
            :data-test="`nav-${item.id}`"
            :aria-current="current === item.id ? 'page' : undefined"
            @click="go(item.id)"
          >
            {{ item.label }}
          </button>
        </div>
      </nav>

      <p class="rail__foot">平台运营 · 内部系统</p>
    </aside>

    <main class="workspace">
      <header class="workspace__head">
        <h1>{{ title }}</h1>
      </header>
      <div class="workspace__body">
        <AnalyticsPage v-if="current === 'analytics'" :api="api" />
        <MerchantConsole v-else-if="current === 'merchant'" :api="api" />
        <SeckillCampaigns v-else-if="current === 'seckill'" :api="api" />
        <ReportQueue v-else-if="current === 'reports'" :api="api" />
        <ModerationQueue v-else-if="current === 'moderation'" :api="api" />
        <FulfillmentQueue v-else :api="api" />
      </div>
    </main>
  </div>
</template>

<style scoped>
.shell {
  display: grid;
  grid-template-columns: 15rem minmax(0, 1fr);
  min-height: 100vh;
}

.rail {
  display: flex;
  flex-direction: column;
  gap: 1.5rem;
  padding: 1.25rem 0.9rem;
  border-right: 1px solid var(--rule);
  background: var(--surface);
}

.brand {
  display: flex;
  align-items: center;
  gap: 0.6rem;
  padding: 0 0.35rem;
}

.brand__mark {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  border-radius: var(--radius);
  background: var(--seal);
  color: #fff;
  font-size: 14px;
  font-weight: 600;
}

.brand__name {
  font-size: 15px;
  font-weight: 600;
  letter-spacing: 0.04em;
}

.rail__group + .rail__group {
  margin-top: 1.25rem;
}

.rail__label {
  padding: 0 0.55rem 0.35rem;
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.08em;
}

.rail__item {
  display: flex;
  width: 100%;
  justify-content: flex-start;
  padding: 0.45rem 0.55rem;
  border: none;
  border-radius: var(--radius);
  background: transparent;
  color: var(--ink-2);
  font-size: 13.5px;
  text-align: left;
}

.rail__item:hover:not(.is-current) {
  background: var(--surface-2);
  color: var(--ink);
}

.rail__item.is-current {
  background: var(--seal-soft);
  color: var(--seal);
  font-weight: 600;
}

.rail__foot {
  margin-top: auto;
  padding: 0 0.55rem;
  color: var(--ink-3);
  font-size: 11.5px;
}

.workspace {
  min-width: 0;
}

.workspace__head {
  padding: 1.1rem 2rem 0.9rem;
  border-bottom: 1px solid var(--rule);
  background: var(--surface);
}

.workspace__head h1 {
  font-size: 17px;
  font-weight: 600;
  letter-spacing: 0.01em;
}

.workspace__body {
  padding: 1.5rem 2rem 3rem;
}

@media (max-width: 720px) {
  .shell {
    grid-template-columns: 1fr;
  }

  .rail {
    flex-direction: row;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.75rem;
    border-right: none;
    border-bottom: 1px solid var(--rule);
  }

  .rail nav {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem;
  }

  .rail__group {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem;
  }

  .rail__group + .rail__group {
    margin-top: 0;
  }

  .rail__label,
  .rail__foot {
    display: none;
  }

  .rail__item {
    width: auto;
  }

  .workspace__head,
  .workspace__body {
    padding-left: 1rem;
    padding-right: 1rem;
  }
}
</style>

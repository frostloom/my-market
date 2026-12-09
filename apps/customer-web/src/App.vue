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
 * The storefront.
 *
 * <p>The shell is the one a buyer expects from a marketplace: a brand bar with
 * a search box, one row of destinations under it, and the page on a light grey
 * band with white cards. The search box filters the catalogue locally for now —
 * the catalogue read is small and the server has no search endpoint — and the
 * filter is stated on the results ("N 件商品") so it is never mistaken for the
 * whole shelf.
 *
 * <p>No router dependency: the app is a handful of screens and a hash, and
 * vue-router would be a dependency the bundle carries forever for a feature the
 * browser already has. The hash keeps the back button working.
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
  { id: 'checkout', label: '购物车' },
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

/**
 * The catalogue's search term.
 *
 * <p>It lives in the shell because the box does: the catalogue reads it, and
 * every other screen keeps it so a buyer who searched, opened an order and
 * came back does not lose the search.
 */
const search = ref('')

function submitSearch() {
  if (current.value !== 'catalog') {
    go('catalog')
  }
}
</script>

<template>
  <div class="shell">
    <header class="header">
      <div class="header__inner">
        <a class="brand" href="#/catalog" @click.prevent="go('catalog')">
          <span class="brand__mark" aria-hidden="true">淘</span>
          <span class="brand__name">商城</span>
        </a>

        <form class="search" role="search" @submit.prevent="submitSearch">
          <input
            v-model="search"
            class="search__input"
            data-test="search"
            type="search"
            placeholder="搜索商品"
            aria-label="搜索商品"
          />
          <button type="submit" class="search__submit btn-primary" data-test="search-submit">
            搜索
          </button>
        </form>

        <nav class="nav" aria-label="主导航">
          <button
            v-for="item in ROUTES"
            :key="item.id"
            type="button"
            class="nav__item"
            :class="{ 'is-current': current === item.id }"
            :data-test="`nav-${item.id}`"
            :aria-current="current === item.id ? 'page' : undefined"
            @click="go(item.id)"
          >
            {{ item.label }}
          </button>
        </nav>
      </div>
    </header>

    <main class="page">
      <CatalogPage v-if="current === 'catalog'" :api="api" :search="search" />
      <CheckoutFlow
        v-else-if="current === 'checkout'"
        :api="api"
        :operation-id="() => operationId"
        @browse="go('catalog')"
      />
      <OrdersPage
        v-else-if="current === 'orders'"
        :api="api"
        :operation-id="() => operationId"
        @review="go('reviews')"
      />
      <WelfarePage v-else-if="current === 'welfare'" :api="api" />
      <ReviewsPage v-else-if="current === 'reviews'" :api="api" />
      <MessagingPage v-else :api="api" />
    </main>
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
}

/* ---- brand bar: the loudest row on the page ---- */

.header {
  position: sticky;
  top: 0;
  z-index: 20;
  border-bottom: 2px solid var(--brand);
  background: var(--surface);
}

.header__inner {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) auto;
  align-items: center;
  gap: 1.5rem;
  max-width: 1240px;
  margin: 0 auto;
  padding: 0.85rem 1.5rem;
}

.brand {
  display: flex;
  align-items: center;
  gap: 0.55rem;
  color: var(--ink);
}

.brand:hover {
  color: var(--ink);
}

.brand__mark {
  display: grid;
  place-items: center;
  width: 40px;
  height: 40px;
  border-radius: 50%;
  background: var(--brand);
  color: #fff;
  font-size: 21px;
  font-weight: 700;
}

.brand__name {
  font-size: 20px;
  font-weight: 700;
  letter-spacing: 0.02em;
}

/* ---- search: the box the page is built around ---- */

.search {
  display: flex;
  max-width: 42rem;
  width: 100%;
  justify-self: center;
}

.search__input {
  flex: 1;
  min-width: 0;
  height: 40px;
  padding: 0 1rem;
  border: 2px solid var(--brand);
  border-right: none;
  border-radius: 999px 0 0 999px;
  background: var(--surface);
  font-size: 14px;
}

.search__input:focus {
  outline: none;
  box-shadow: 0 0 0 3px var(--brand-soft);
}

.search__submit {
  height: 40px;
  padding: 0 1.6rem;
  border-radius: 0 999px 999px 0;
  font-size: 14px;
}

/* ---- nav ---- */

.nav {
  display: flex;
  gap: 0.15rem;
}

.nav__item {
  position: relative;
  height: 40px;
  padding: 0 0.7rem;
  border: none;
  background: transparent;
  color: var(--ink-2);
  font-size: 14px;
  white-space: nowrap;
}

.nav__item:hover:not(.is-current) {
  border-color: transparent;
  background: var(--brand-soft);
  color: var(--brand);
}

.nav__item.is-current {
  color: var(--brand);
  font-weight: 600;
}

.nav__item.is-current::after {
  content: '';
  position: absolute;
  left: 0.7rem;
  right: 0.7rem;
  bottom: -0.85rem;
  height: 2px;
  border-radius: 2px;
  background: var(--brand);
}

/* ---- page ---- */

.page {
  max-width: 1240px;
  margin: 0 auto;
  padding: 1.25rem 1.5rem 3rem;
}

@media (max-width: 960px) {
  .header__inner {
    grid-template-columns: auto minmax(0, 1fr);
    gap: 0.75rem;
    padding: 0.7rem 1rem;
  }

  .nav {
    grid-column: 1 / -1;
    overflow-x: auto;
    padding-bottom: 0.15rem;
  }

  .nav__item.is-current::after {
    bottom: 0;
  }

  .page {
    padding: 1rem 1rem 2.5rem;
  }
}

@media (max-width: 600px) {
  .brand__name {
    display: none;
  }

  .search__submit {
    padding: 0 1rem;
  }
}
</style>

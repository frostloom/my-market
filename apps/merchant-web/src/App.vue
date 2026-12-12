<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { MerchantApi, type Shop } from './shared/api'
import Feedback from './shared/Feedback.vue'
import OnboardingPage from './onboarding/OnboardingPage.vue'
import ShopsPage from './shops/ShopsPage.vue'
import ProductsPage from './products/ProductsPage.vue'
import ShopOrdersPage from './orders/ShopOrdersPage.vue'
import ShopReviewsPage from './reviews/ShopReviewsPage.vue'
import MembersPage from './members/MembersPage.vue'

/**
 * The merchant console.
 *
 * <p>A merchant's first question is "which shop am I looking at?" — a merchant
 * may run more than one. So the shell opens by reading the shops, and every
 * screen is scoped to the chosen one; a shop the token does not run is refused
 * by the server and shown as a refusal, never as an empty page.
 *
 * <p>The shop id lives in the hash (`#/products?shop=7`) so a reload keeps the
 * merchant where they were and the back button works.
 */
const props = defineProps<{ api?: MerchantApi }>()

const api = props.api ?? new MerchantApi(import.meta.env.VITE_API_BASE_URL ?? '')

type Route = 'products' | 'orders' | 'reviews' | 'members' | 'shops'

const ROUTES: { id: Route; label: string }[] = [
  { id: 'products', label: '商品' },
  { id: 'orders', label: '订单' },
  { id: 'reviews', label: '评价' },
  { id: 'members', label: '成员' },
  { id: 'shops', label: '店铺' },
]

function parseHash(): { route: Route; shop: number | null } {
  const raw = window.location.hash.replace(/^#\/?/, '')
  const [path, query] = raw.split('?')
  const route = (ROUTES.find((r) => r.id === path)?.id ?? 'products') as Route
  const shop = new URLSearchParams(query ?? '').get('shop')
  return { route, shop: shop === null ? null : Number(shop) }
}

const state = ref(parseHash())

window.addEventListener('hashchange', () => {
  state.value = parseHash()
})

function go(next: Route, shop: number | null = shopId.value) {
  const query = shop === null ? '' : `?shop=${shop}`
  window.location.hash = `#/${next}${query}`
}

const shops = ref<Shop[]>([])
const shopsLoaded = ref(false)
const shopsError = ref('')
const shopId = ref<number | null>(state.value.shop)

const currentShop = computed(() => shops.value.find((s) => s.shopId === shopId.value) ?? null)
const visibleRoutes = computed(() =>
  currentShop.value?.role === 'OWNER' ? ROUTES : ROUTES.filter((item) => item.id !== 'members'),
)

async function loadShops() {
  shopsError.value = ''
  try {
    shops.value = await api.myShops()
    shopsLoaded.value = true
    // A merchant who runs one shop should not have to pick it every visit.
    if (shopId.value === null && shops.value.length === 1) {
      shopId.value = shops.value[0].shopId
    }
  } catch (failure) {
    shopsLoaded.value = false
    shopsError.value = failure instanceof Error ? failure.message : '店铺加载失败'
  }
}

function choose(shop: number) {
  shopId.value = shop
  go(state.value.route, shop)
}

onMounted(loadShops)
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="topbar__inner">
        <div class="brand">
          <span class="brand__mark" aria-hidden="true">店</span>
          <span class="brand__text">
            <span class="brand__name">商家中心</span>
            <span class="brand__tag">{{ currentShop ? currentShop.name : '选择店铺开始' }}</span>
          </span>
        </div>

        <label v-if="shops.length > 0" class="shop-picker">
          <span class="shop-picker__label">当前店铺</span>
          <select
            :value="shopId ?? ''"
            data-test="shop-select"
            @change="choose(Number(($event.target as HTMLSelectElement).value))"
          >
            <option v-for="shop in shops" :key="shop.shopId" :value="shop.shopId">
              {{ shop.name }}（#{{ shop.shopId }}）
            </option>
          </select>
        </label>

        <nav class="tabs" aria-label="主导航">
          <button
            v-for="item in visibleRoutes"
            :key="item.id"
            type="button"
            class="tabs__item"
            :class="{ 'is-current': state.route === item.id }"
            :data-test="`nav-${item.id}`"
            :aria-current="state.route === item.id ? 'page' : undefined"
            @click="go(item.id)"
          >
            {{ item.label }}
          </button>
        </nav>
      </div>
    </header>

    <main class="page">
      <Feedback :error="shopsError" />

      <p v-if="!shopsLoaded && !shopsError" class="empty">正在读取你的店铺…</p>

      <!--
        No shop yet is three states, not one: never applied, waiting for review,
        and turned down. The shop list is empty in all three, so the console
        hands the question to the onboarding screen, which reads the
        application and offers the form only when one is legal.
      -->
      <OnboardingPage v-else-if="shopsLoaded && shops.length === 0" :api="api" @changed="loadShops" />

      <p v-else-if="shopsLoaded && shopId === null" class="empty">
        选择一家店铺开始。
      </p>

      <template v-else-if="shopsLoaded && shopId !== null">
        <ProductsPage v-if="state.route === 'products'" :api="api" :shop-id="shopId" />
        <ShopOrdersPage v-else-if="state.route === 'orders'" :api="api" :shop-id="shopId" />
        <ShopReviewsPage v-else-if="state.route === 'reviews'" :api="api" :shop-id="shopId" />
        <MembersPage v-else-if="state.route === 'members'" :api="api" :shop-id="shopId" />
        <ShopsPage v-else :shops="shops" :current="shopId" @choose="choose" />
      </template>
    </main>
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
}

.topbar {
  position: sticky;
  top: 0;
  z-index: 20;
  border-bottom: 2px solid var(--brand);
  background: var(--surface);
}

.topbar__inner {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 1rem 2rem;
  max-width: 1240px;
  margin: 0 auto;
  padding: 0.8rem 1.5rem;
}

.brand {
  display: flex;
  align-items: center;
  gap: 0.6rem;
}

.brand__mark {
  display: grid;
  place-items: center;
  width: 38px;
  height: 38px;
  border-radius: 10px;
  background: var(--brand);
  color: #fff;
  font-size: 18px;
  font-weight: 700;
}

.brand__text {
  display: grid;
  line-height: 1.25;
}

.brand__name {
  font-size: 16px;
  font-weight: 700;
}

.brand__tag {
  color: var(--ink-3);
  font-size: 11.5px;
}

.shop-picker {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  color: var(--ink-3);
  font-size: 12px;
}

.shop-picker select {
  height: 34px;
}

.tabs {
  display: flex;
  gap: 0.1rem;
  margin-left: auto;
}

.tabs__item {
  position: relative;
  height: 38px;
  padding: 0 0.75rem;
  border: none;
  background: transparent;
  color: var(--ink-2);
  font-size: 14px;
  white-space: nowrap;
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
  left: 0.75rem;
  right: 0.75rem;
  bottom: -0.8rem;
  height: 2px;
  border-radius: 2px;
  background: var(--brand);
}

.page {
  max-width: 1240px;
  margin: 0 auto;
  padding: 1.25rem 1.5rem 3rem;
}

@media (max-width: 860px) {
  .topbar__inner {
    gap: 0.6rem;
    padding: 0.7rem 1rem;
  }

  .tabs {
    margin-left: 0;
    overflow-x: auto;
  }

  .tabs__item.is-current::after {
    bottom: 0;
  }

  .page {
    padding: 1rem 1rem 2.5rem;
  }
}
</style>

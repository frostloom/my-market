<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiClient, ApiError, type Cart, type Product } from '../shared/api'
import { addToCart, listSellableProducts } from './catalog'
import { yuan } from '../shared/api'
import ProductArt from '../shared/ProductArt.vue'
import Feedback from '../shared/Feedback.vue'

/**
 * The catalogue: a shelf of product cards, with the cart beside it.
 *
 * <p>Two things this page deliberately does not do. It does not keep a local
 * cart: every add returns the server's cart, and the total shown is that
 * response's `payableCents`, so the number the buyer reads is the one checkout
 * will charge. And it does not hide a failed add — the page says which product
 * failed and why, because a click that silently does nothing is worse than an
 * error.
 *
 * <p>The search term is the shell's, because the search box is. Filtering here
 * is local: the catalogue read is the whole shelf and the server has no search
 * endpoint. The results line states how many products matched, so a filtered
 * shelf is never mistaken for everything the market sells.
 */
const props = defineProps<{ api: ApiClient; search?: string }>()

const products = ref<Product[]>([])
const cart = ref<Cart | null>(null)
const error = ref('')
const notice = ref('')
const busy = ref(false)
/** Whether the catalogue read has answered. An empty shelf is not "loading". */
const loaded = ref(false)

const term = computed(() => (props.search ?? '').trim().toLowerCase())

const visible = computed(() => {
  if (term.value === '') {
    return products.value
  }
  return products.value.filter((product) => product.name.toLowerCase().includes(term.value))
})

const cartCount = computed(() => (cart.value?.lines ?? []).reduce((sum, l) => sum + l.quantity, 0))

async function load() {
  error.value = ''
  busy.value = true
  try {
    products.value = await listSellableProducts(props.api)
    cart.value = await props.api.getCart()
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '商品加载失败'
  } finally {
    busy.value = false
  }
}

async function add(product: Product) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    cart.value = await props.api.addToCart(product.productId, 1)
    notice.value = `已加入购物车：${product.name}`
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '加入购物车失败'
  } finally {
    busy.value = false
  }
}

async function setQuantity(lineId: string, quantity: number) {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.setCartQuantity(lineId, quantity)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '修改数量失败'
  } finally {
    busy.value = false
  }
}

async function remove(lineId: string) {
  error.value = ''
  busy.value = true
  try {
    cart.value = await props.api.removeCartLine(lineId)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '删除失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="catalog">
    <Feedback :error="error" :notice="notice" />

    <div class="layout">
      <section class="shelf" data-test="products">
        <div class="shelf__head">
          <h1>{{ term === '' ? '猜你喜欢' : `“${props.search}” 的搜索结果` }}</h1>
          <span v-if="loaded" class="shelf__count num" data-test="product-count">
            {{ visible.length }} 件商品
          </span>
        </div>

        <p v-if="loaded && visible.length === 0 && !busy" class="empty" data-test="no-products">
          {{ term === '' ? '暂无可售商品' : '没有找到匹配的商品' }}
          <span class="empty__hint">
            {{ term === '' ? '商家上架后商品会出现在这里。' : '换个关键词试试。' }}
          </span>
        </p>

        <ul v-else-if="visible.length > 0" class="grid">
          <li
            v-for="product in visible"
            :key="product.productId"
            class="card"
            data-test="product"
          >
            <ProductArt :name="product.name" :id="product.productId" size="card" />
            <div class="card__body">
              <p class="card__name" data-test="product-name">{{ product.name }}</p>
              <p class="card__price" data-test="product-price">
                <span class="card__yuan">¥</span>{{ yuan(product.priceCents) }}
              </p>
            </div>
            <button
              type="button"
              class="card__add"
              :data-test="`add-${product.productId}`"
              :disabled="busy"
              @click="add(product)"
            >
              加入购物车
            </button>
          </li>
        </ul>
      </section>

      <aside class="cart" data-test="cart">
        <div class="cart__head">
          <h2>购物车</h2>
          <span v-if="cartCount > 0" class="cart__count num" data-test="cart-count">
            {{ cartCount }} 件
          </span>
        </div>

        <p v-if="cart && cart.lines.length === 0" class="cart__empty" data-test="cart-empty">
          购物车还是空的
          <span class="empty__hint">点商品上的「加入购物车」开始。</span>
        </p>

        <ul v-else-if="cart" class="cart__lines">
          <li v-for="line in cart.lines" :key="line.lineId" class="line" data-test="cart-line">
            <ProductArt :name="line.productName" :id="line.lineId" size="thumb" />
            <div class="line__body">
              <p class="line__name">{{ line.productName }}</p>
              <p class="line__price num">¥{{ yuan(line.unitPriceCents) }}</p>
            </div>
            <div class="stepper">
              <button
                type="button"
                class="stepper__btn"
                :aria-label="`减少 ${line.productName} 的数量`"
                :disabled="busy"
                @click="setQuantity(line.lineId, line.quantity - 1)"
              >
                −
              </button>
              <span class="stepper__value num" data-test="line-quantity">{{ line.quantity }}</span>
              <button
                type="button"
                class="stepper__btn"
                :aria-label="`增加 ${line.productName} 的数量`"
                :disabled="busy"
                @click="setQuantity(line.lineId, line.quantity + 1)"
              >
                +
              </button>
            </div>
            <button
              type="button"
              class="line__remove btn-quiet"
              :data-test="`remove-${line.lineId}`"
              :aria-label="`删除 ${line.productName}`"
              :disabled="busy"
              @click="remove(line.lineId)"
            >
              删除
            </button>
          </li>
        </ul>

        <div v-if="cart" class="cart__foot">
          <p class="cart__row">
            <span>运费</span>
            <span class="num" data-test="shipping">¥{{ yuan(cart.shippingCents) }}</span>
          </p>
          <p class="cart__row cart__row--total">
            <span>应付</span>
            <span class="num cart__total" data-test="payable">¥{{ yuan(cart.payableCents) }}</span>
          </p>
        </div>
      </aside>
    </div>
  </div>
</template>

<style scoped>
.layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 21rem;
  gap: 1.25rem;
  align-items: start;
}

/* ---- shelf ---- */

.shelf__head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 1rem;
  margin-bottom: 0.9rem;
}

.shelf__head h1 {
  font-size: 20px;
  font-weight: 600;
}

.shelf__count {
  color: var(--ink-3);
  font-size: 12.5px;
}

.grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(11.5rem, 1fr));
  gap: 0.9rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

.card {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: var(--radius);
  background: var(--surface);
  transition: box-shadow 140ms ease, transform 140ms ease;
}

.card:hover {
  box-shadow: var(--shadow-hover);
  transform: translateY(-2px);
}

.card__body {
  display: grid;
  gap: 0.35rem;
  padding: 0.75rem 0.85rem 0;
}

.card__name {
  display: -webkit-box;
  overflow: hidden;
  min-height: 2.9em;
  color: var(--ink);
  font-size: 13.5px;
  line-height: 1.45;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
}

.card__price {
  color: var(--brand);
  font-size: 20px;
  font-weight: 600;
  line-height: 1.2;
}

.card__yuan {
  margin-right: 0.1em;
  font-size: 13px;
}

.card__add {
  margin: 0.7rem 0.85rem 0.85rem;
  height: 32px;
  border-color: var(--brand-line);
  color: var(--brand);
  font-size: 13px;
}

.card__add:hover:not(:disabled) {
  border-color: var(--brand);
  background: var(--brand);
  color: #fff;
}

/* ---- cart ---- */

.cart {
  position: sticky;
  top: 5.5rem;
  padding: 1rem 1.1rem 1.15rem;
  border-radius: var(--radius);
  background: var(--surface);
}

.cart__head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  margin-bottom: 0.85rem;
}

.cart__head h2 {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  font-size: 16px;
  font-weight: 600;
}

.cart__head h2::before {
  content: '';
  width: 3px;
  height: 15px;
  border-radius: 2px;
  background: var(--brand);
}

.cart__count {
  color: var(--brand);
  font-size: 12.5px;
}

.cart__empty {
  padding: 1.75rem 0.5rem;
  text-align: center;
  color: var(--ink-3);
  font-size: 13px;
}

.cart__lines {
  display: grid;
  gap: 0.35rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

.line {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) auto;
  align-items: center;
  gap: 0.6rem;
  padding: 0.6rem 0;
  border-bottom: 1px solid var(--rule);
}

.line__body {
  min-width: 0;
}

.line__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 13px;
}

.line__price {
  color: var(--brand);
  font-size: 12.5px;
}

.stepper {
  display: inline-flex;
  align-items: center;
  border: 1px solid var(--rule-strong);
  border-radius: var(--radius-sm);
}

.stepper__btn {
  width: 26px;
  height: 26px;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--ink-2);
  font-size: 15px;
}

.stepper__btn:hover:not(:disabled) {
  background: var(--brand-soft);
  color: var(--brand);
}

.stepper__value {
  min-width: 1.8rem;
  text-align: center;
  font-size: 13px;
}

.line__remove {
  grid-column: 2 / -1;
  justify-self: start;
  height: auto;
  padding: 0.1rem 0;
  font-size: 12px;
}

.cart__foot {
  margin-top: 0.9rem;
  padding-top: 0.9rem;
  border-top: 1px solid var(--rule);
}

.cart__row {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  color: var(--ink-2);
  font-size: 13px;
}

.cart__row--total {
  margin-top: 0.4rem;
  color: var(--ink);
  font-size: 14px;
}

.cart__total {
  color: var(--brand);
  font-size: 22px;
  font-weight: 600;
}

@media (max-width: 960px) {
  .layout {
    grid-template-columns: 1fr;
  }

  .cart {
    position: static;
  }
}
</style>

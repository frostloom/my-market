<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import type { MerchantApplication, OperationsApi, Product, ReviewDecision } from '../shared/api'
import { ApiError } from '../shared/api'

/**
 * Onboarding → approval → product, in one thin console.
 *
 * <p>Two roles on one screen, because the platform operator is the one person
 * who runs both sides of this flow today. The applicant is the verified token's
 * subject, so the form carries only the shop's own facts; the queue and the
 * approval are the platform's, and the server refuses them to a token without
 * the operator role — a refusal this screen shows rather than hides.
 *
 * <p>Every command sends the version the screen read, so a stale screen loses
 * on the server instead of overwriting. An approval answers the shop id it
 * minted, which is filled in below: the merchant then drafts against a shop
 * that exists, instead of typing an id nothing recognises.
 */
const props = defineProps<{ api: OperationsApi }>()

const shopName = ref('')
const contactPhone = ref('')
const applicationId = ref<number | null>(null)
const queue = ref<MerchantApplication[]>([])
/**
 * Whether the queue has answered at least once.
 *
 * <p>An empty list before the read returns is not the same fact as "nothing is
 * waiting": a page that showed the empty state on first render would tell an
 * operator the queue is clear while the request is still in flight — or while
 * it is hanging.
 */
const queueLoaded = ref(false)
const shopId = ref('')
const productName = ref('')
const priceYuan = ref('')
const product = ref<Product | null>(null)
/**
 * The shop's products, as the server holds them.
 *
 * <p>Read back rather than remembered: the console drafts a product and then
 * reloads, and a screen that only knew about the product it just made would
 * lose every earlier one. The prices come from the store, so what is shown is
 * what a buyer would be charged.
 */
const shopProducts = ref<Product[]>([])
/** Whether the listing has answered. An empty list is not "no products" yet. */
const productsLoaded = ref(false)
const error = ref('')
const notice = ref('')
const busy = ref(false)

const canDraft = computed(() => shopId.value.trim() !== '')

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError ? failure.message : fallback
}

function yuan(cents: number): string {
  return (cents / 100).toFixed(2)
}

async function apply() {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    applicationId.value = await props.api.applyAsMerchant(shopName.value, contactPhone.value)
    notice.value = `申请已提交（编号 ${applicationId.value}），等待平台审核`
    await loadQueue()
  } catch (failure) {
    error.value = message(failure, '申请提交失败')
  } finally {
    busy.value = false
  }
}

/**
 * The operator's queue.
 *
 * <p>A 403 is shown, not treated as "no applications": the two mean different
 * things, and an empty list would tell an operator without the role that
 * nothing is waiting.
 */
async function loadQueue() {
  error.value = ''
  try {
    queue.value = await props.api.listApplications()
  } catch (failure) {
    queue.value = []
    error.value = message(failure, '审核队列加载失败')
  } finally {
    queueLoaded.value = true
  }
}

async function approve(application: MerchantApplication) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    const approved = await props.api.approveApplication(
      application.applicationId,
      application.version,
    )
    shopId.value = String(approved.shopId)
    notice.value = `已通过「${application.shopName}」，店铺编号 ${approved.shopId}`
    await loadQueue()
  } catch (failure) {
    error.value = message(failure, '审核通过失败')
  } finally {
    busy.value = false
  }
}

async function createProduct() {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    // The price is entered in yuan and crosses the wire as integer fen.
    const priceCents = Math.round(Number(priceYuan.value) * 100)
    product.value = await props.api.createProductDraft(shopId.value.trim(), productName.value, priceCents)
    await loadProducts()
  } catch (failure) {
    error.value = message(failure, '商品草稿创建失败')
  } finally {
    busy.value = false
  }
}

/**
 * The shop's products.
 *
 * <p>A 403 is shown, not treated as an empty shop: the two mean different
 * things, and "no products" would tell a merchant without the shop that they
 * have nothing.
 */
async function loadProducts() {
  error.value = ''
  const shop = shopId.value.trim()
  if (shop === '') {
    return
  }
  busy.value = true
  try {
    shopProducts.value = await props.api.listProducts(shop)
    productsLoaded.value = true
  } catch (failure) {
    shopProducts.value = []
    productsLoaded.value = false
    error.value = message(failure, '商品列表加载失败')
  } finally {
    busy.value = false
  }
}

/** Puts a listed product under the actions, with the version the list showed. */
function selectListed(listed: Product) {
  product.value = listed
}

async function submitProduct() {
  if (!product.value) {
    return
  }
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    product.value = await props.api.submitProduct(product.value.productId, product.value.version)
    await loadProducts()
  } catch (failure) {
    error.value = message(failure, '提交审核失败')
  } finally {
    busy.value = false
  }
}

async function review(decision: ReviewDecision) {
  if (!product.value) {
    return
  }
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    product.value = await props.api.reviewProduct(product.value.productId, decision, product.value.version)
    await loadProducts()
  } catch (failure) {
    error.value = message(failure, decision === 'APPROVE' ? '审核通过失败' : '驳回失败')
  } finally {
    busy.value = false
  }
}

onMounted(loadQueue)
</script>

<template>
  <main class="merchant-console">
    <h1>商家控制台</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <section>
      <h2>开店申请</h2>
      <label>
        店铺名称
        <input v-model="shopName" data-test="shop-name" type="text" />
      </label>
      <label>
        联系电话
        <input v-model="contactPhone" data-test="contact-phone" type="tel" />
      </label>
      <button type="button" data-test="apply" :disabled="busy" @click="apply">提交申请</button>
    </section>

    <section>
      <h2>待审核</h2>
      <p v-if="queueLoaded && queue.length === 0" data-test="no-applications">暂无待审核申请</p>
      <ul>
        <li v-for="application in queue" :key="application.applicationId" data-test="application">
          <span data-test="application-shop">{{ application.shopName }}</span>
          <span data-test="application-phone">{{ application.contactPhone }}</span>
          <button
            type="button"
            :data-test="`approve-${application.applicationId}`"
            :disabled="busy"
            @click="approve(application)"
          >
            通过
          </button>
        </li>
      </ul>
    </section>

    <section>
      <h2>店铺</h2>
      <label>
        店铺编号
        <input v-model="shopId" data-test="shop-id" type="text" />
      </label>
      <p v-if="!canDraft" data-test="shop-required">审核通过后店铺编号会自动填入</p>
    </section>

    <section v-if="canDraft">
      <h2>商品</h2>
      <label>
        商品名称
        <input v-model="productName" data-test="product-name" type="text" />
      </label>
      <label>
        价格（元）
        <input v-model="priceYuan" data-test="product-price" type="text" inputmode="decimal" />
      </label>
      <button type="button" data-test="create-product" :disabled="busy" @click="createProduct">
        创建草稿
      </button>
      <button type="button" data-test="refresh-products" :disabled="busy" @click="loadProducts">
        刷新商品
      </button>

      <p v-if="productsLoaded && shopProducts.length === 0 && !busy" data-test="no-products">
        该店铺还没有商品
      </p>
      <ul v-if="shopProducts.length > 0" data-test="product-list">
        <li v-for="listed in shopProducts" :key="listed.productId" :data-test="`product-row-${listed.productId}`">
          <span data-test="listed-name">{{ listed.name }}</span>
          <span data-test="listed-price">¥{{ yuan(listed.priceCents) }}</span>
          <span data-test="listed-status">{{ listed.status }}</span>
          <button type="button" :disabled="busy" @click="selectListed(listed)">操作</button>
        </li>
      </ul>

      <div v-if="product" data-test="product">
        <p data-test="product-status">{{ product.productId }} — {{ product.name }} — {{ product.status }}</p>
        <button
          v-if="product.status === 'DRAFT'"
          type="button"
          data-test="submit-product"
          :disabled="busy"
          @click="submitProduct"
        >
          提交审核
        </button>
        <template v-if="product.status === 'PENDING_REVIEW'">
          <button type="button" data-test="approve-product" :disabled="busy" @click="review('APPROVE')">
            审核通过
          </button>
          <button type="button" data-test="reject-product" :disabled="busy" @click="review('REJECT')">
            驳回
          </button>
        </template>
      </div>
    </section>
  </main>
</template>

<style scoped>
.merchant-console {
  max-width: 40rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

label {
  display: block;
  margin: 0.5rem 0;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}

button {
  margin: 0.5rem 0.5rem 0.5rem 0;
}
</style>

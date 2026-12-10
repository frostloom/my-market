<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import type { MerchantApplication, OperationsApi, Product, ProductStatus, ReviewDecision } from '../shared/api'
import { ApiError } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { money, describeFailure } from '../shared/format'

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
 *
 * <p>The layout follows the order the work happens: an application arrives,
 * the platform decides, the shop exists, its products are drafted and sent for
 * review. The shop id is the hinge between the two halves, so it sits between
 * them and is filled in by the approval above it.
 */
const props = defineProps<{ api: OperationsApi }>()

const PRODUCT_TONES: Record<ProductStatus, 'seal' | 'amber' | 'pine' | 'slate'> = {
  DRAFT: 'slate',
  PENDING_REVIEW: 'seal',
  PUBLISHED: 'pine',
  DELISTED: 'slate',
}

const PRODUCT_LABELS: Record<ProductStatus, string> = {
  DRAFT: '草稿',
  PENDING_REVIEW: '待审核',
  PUBLISHED: '已上架',
  DELISTED: '已下架',
}

const shopName = ref('')
const contactPhone = ref('')
const applicationId = ref<number | null>(null)
/**
 * The platform's own onboarding form.
 *
 * <p>The applicant form above opens an application for whoever is signed in —
 * which, on this console, is the operator. Opening an account for a merchant is
 * a different action: the operator names the merchant's subject, and the server
 * refuses the route to anyone without the operator role.
 */
const onBehalfSubject = ref('')
const onBehalfShop = ref('')
const onBehalfPhone = ref('')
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
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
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
    // Only a successful read answers "is anything waiting?". A refusal is not
    // an empty queue — marking it loaded would render 暂无待审核申请 beside the
    // 403 and tell an operator without the role the queue is clear.
    queueLoaded.value = true
  } catch (failure) {
    queue.value = []
    queueLoaded.value = false
    error.value = message(failure, '审核队列加载失败')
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
    await loadProducts()
  } catch (failure) {
    error.value = message(failure, '审核通过失败')
  } finally {
    busy.value = false
  }
}

/**
 * Turns an application down.
 *
 * <p>This is the decision that frees the applicant: one subject holds at most
 * one pending application, so a queue with no way to reject keeps a mistyped
 * application in front of every reviewer forever and blocks the applicant from
 * trying again. The row stays on the server as REJECTED; it leaves this queue.
 */
async function reject(application: MerchantApplication) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await props.api.rejectApplication(application.applicationId, application.version)
    notice.value = `已驳回「${application.shopName}」，申请人可以重新提交`
    await loadQueue()
  } catch (failure) {
    // A refused rejection leaves the row where it was, so the queue is reloaded
    // rather than assumed: a 409 means another reviewer already decided it.
    // The refusal is set *after* the reload because loadQueue clears the error
    // it did not raise — setting it first would erase the message.
    await loadQueue()
    if (error.value === '') {
      error.value = message(failure, '驳回失败')
    }
  } finally {
    busy.value = false
  }
}

/**
 * Opens an application in a merchant's name.
 *
 * <p>Not {@link apply}: that one takes the applicant from the token, and on
 * this console the token belongs to the operator. This route names the
 * merchant's subject and the server refuses it to a non-operator.
 */
async function applyOnBehalf() {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    const id = await props.api.applyForMerchant(
      onBehalfSubject.value.trim(),
      onBehalfShop.value,
      onBehalfPhone.value,
    )
    notice.value = `已为 ${onBehalfSubject.value.trim()} 提交申请（编号 ${id}），等待审核`
    onBehalfSubject.value = ''
    onBehalfShop.value = ''
    onBehalfPhone.value = ''
    await loadQueue()
  } catch (failure) {
    error.value = message(failure, '代商家提交申请失败')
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
    productName.value = ''
    priceYuan.value = ''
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
  <div class="merchant-console">
    <Feedback :error="error" :notice="notice" />

    <section class="section first">
      <div class="section__head">
        <h2>开店申请</h2>
        <span class="section__hint">申请人身份来自登录 token</span>
      </div>
      <div class="toolbar">
        <label class="field grow">
          店铺名称
          <input v-model="shopName" data-test="shop-name" type="text" />
        </label>
        <label class="field grow">
          联系电话
          <input v-model="contactPhone" data-test="contact-phone" type="tel" />
        </label>
        <button type="button" class="btn-primary" data-test="apply" :disabled="busy" @click="apply">
          提交申请
        </button>
      </div>
      <p class="section__hint form-hint">
        这里提交的是你本人的开店申请；给商家开通账号请用下面的"平台开通"。
      </p>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>平台开通</h2>
        <span class="section__hint">以商家本人的身份提交申请，仅平台运营可用</span>
      </div>
      <div class="toolbar">
        <label class="field grow">
          商家账号（subject）
          <input v-model="onBehalfSubject" data-test="on-behalf-subject" type="text" />
        </label>
        <label class="field grow">
          店铺名称
          <input v-model="onBehalfShop" data-test="on-behalf-shop" type="text" />
        </label>
        <label class="field grow">
          联系电话
          <input v-model="onBehalfPhone" data-test="on-behalf-phone" type="tel" />
        </label>
        <button
          type="button"
          class="btn-primary"
          data-test="on-behalf-apply"
          :disabled="busy"
          @click="applyOnBehalf"
        >
          为商家提交
        </button>
      </div>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>待审核</h2>
        <span class="section__hint">通过后生成店铺编号；驳回后申请人可重新提交</span>
      </div>
      <p v-if="queueLoaded && queue.length === 0" class="empty" data-test="no-applications">
        暂无待审核申请
        <span class="empty__hint">商家提交开店申请后会出现在这里。</span>
      </p>
      <div v-else-if="queue.length > 0" class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>申请</th>
              <th>申请人</th>
              <th>店铺名称</th>
              <th>联系电话</th>
              <th class="is-actions">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="application in queue" :key="application.applicationId" data-test="application">
              <td class="num is-id is-muted">{{ application.applicationId }}</td>
              <td class="num is-id" data-test="application-subject">{{ application.subjectId }}</td>
              <td class="nowrap" data-test="application-shop">{{ application.shopName }}</td>
              <td class="num is-id" data-test="application-phone">{{ application.contactPhone }}</td>
              <td class="is-actions">
                <button
                  type="button"
                  class="btn-primary"
                  :data-test="`approve-${application.applicationId}`"
                  :disabled="busy"
                  @click="approve(application)"
                >
                  通过
                </button>
                <button
                  type="button"
                  class="btn-quiet is-seal"
                  :data-test="`reject-${application.applicationId}`"
                  :disabled="busy"
                  @click="reject(application)"
                >
                  驳回
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section class="section shop">
      <div class="section__head">
        <h2>店铺</h2>
        <span class="section__hint">商品操作针对这个店铺</span>
      </div>
      <label class="field shop__field">
        店铺编号
        <input v-model="shopId" data-test="shop-id" type="text" inputmode="numeric" @blur="loadProducts" />
      </label>
      <p v-if="!canDraft" class="shop__hint" data-test="shop-required">
        审核通过后店铺编号会自动填入，也可以手动输入已有店铺。
      </p>
    </section>

    <section v-if="canDraft" class="section">
      <div class="section__head">
        <h2>商品</h2>
        <span class="section__hint">草稿 → 提交审核 → 平台审核</span>
      </div>

      <div class="toolbar">
        <label class="field grow">
          商品名称
          <input v-model="productName" data-test="product-name" type="text" />
        </label>
        <label class="field price">
          价格（元）
          <input v-model="priceYuan" data-test="product-price" type="text" inputmode="decimal" />
        </label>
        <button type="button" class="btn-primary" data-test="create-product" :disabled="busy" @click="createProduct">
          创建草稿
        </button>
        <button type="button" class="btn-quiet" data-test="refresh-products" :disabled="busy" @click="loadProducts">
          刷新商品
        </button>
      </div>

      <p v-if="productsLoaded && shopProducts.length === 0 && !busy" class="empty" data-test="no-products">
        该店铺还没有商品
        <span class="empty__hint">创建一个草稿，提交后进入平台审核。</span>
      </p>

      <div v-if="shopProducts.length > 0" class="table-wrap" data-test="product-list">
        <table class="table products">
          <thead>
            <tr>
              <th>编号</th>
              <th>商品</th>
              <th class="is-num">价格</th>
              <th>状态</th>
              <th class="is-actions">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="listed in shopProducts"
              :key="listed.productId"
              :class="{ 'is-selected': product?.productId === listed.productId }"
              :data-test="`product-row-${listed.productId}`"
            >
              <td class="num is-muted">{{ listed.productId }}</td>
              <td data-test="listed-name">
                <span class="thumb" aria-hidden="true">{{ listed.name.slice(0, 1) }}</span>
                <span class="name">{{ listed.name }}</span>
              </td>
              <td class="is-num price" data-test="listed-price">¥{{ money(listed.priceCents) }}</td>
              <td data-test="listed-status">
                <StatusPill
                  :label="PRODUCT_LABELS[listed.status] ?? listed.status"
                  :tone="PRODUCT_TONES[listed.status] ?? 'slate'"
                />
              </td>
              <td class="is-actions">
                <button type="button" class="btn-quiet" :disabled="busy" @click="selectListed(listed)">
                  选中
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div v-if="product" class="focus" data-test="product">
        <p class="focus__title" data-test="product-status">
          <span class="num">{{ product.productId }}</span>
          <span>{{ product.name }}</span>
          <StatusPill
            :label="PRODUCT_LABELS[product.status] ?? product.status"
            :tone="PRODUCT_TONES[product.status] ?? 'slate'"
          />
        </p>
        <div class="row">
          <button
            v-if="product.status === 'DRAFT'"
            type="button"
            class="btn-primary"
            data-test="submit-product"
            :disabled="busy"
            @click="submitProduct"
          >
            提交审核
          </button>
          <template v-if="product.status === 'PENDING_REVIEW'">
            <button type="button" class="btn-primary" data-test="approve-product" :disabled="busy" @click="review('APPROVE')">
              审核通过
            </button>
            <button type="button" class="btn-quiet is-seal" data-test="reject-product" :disabled="busy" @click="review('REJECT')">
              驳回
            </button>
          </template>
          <span v-if="product.status === 'PUBLISHED'" class="focus__note">已上架，买家可见。</span>
          <span v-if="product.status === 'DELISTED'" class="focus__note">已下架，重新提交可再次进入审核。</span>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.merchant-console {
  max-width: 100%;
}

.first {
  margin-top: 0;
}

.grow {
  flex: 1 1 14rem;
}

.price {
  flex: 0 0 8rem;
}

.shop {
  padding: 1.25rem 1.5rem 1.5rem;
}

.shop__field {
  max-width: 14rem;
}

.shop__hint {
  margin-top: 0.5rem;
  color: var(--ink-3);
  font-size: 12px;
}

/*
 * The sentence that keeps the two onboarding forms apart. It is a hint, not a
 * warning: the applicant form is correct for the operator's own shop, and the
 * failure it prevents is someone else's account being opened by accident.
 */
.form-hint {
  margin-top: 0.6rem;
}

/*
 * On a narrow screen the table scrolls rather than crushing its cells: a
 * shop name broken to one character per line and an approval button cut off
 * at the edge are both worse than a sideways scroll.
 */
.table {
  min-width: 34rem;
}

.nowrap {
  white-space: nowrap;
}

/*
 * A product row reads like a listing: a thumbnail, the name beside it, and the
 * price in brand orange. The thumbnail is the name's first character — the
 * catalog carries no image, and an empty grey box would look broken.
 */
.products {
  min-width: 0;
}
.products td[data-test='listed-name'] {
  display: flex;
  align-items: center;
  gap: 0.65rem;
}

.thumb {
  display: grid;
  flex: none;
  place-items: center;
  width: 40px;
  height: 40px;
  border-radius: var(--radius-sm);
  background: linear-gradient(135deg, var(--brand-soft), #ffe4d6);
  color: var(--brand);
  font-size: 16px;
  font-weight: 600;
}

.name {
  font-size: 13.5px;
}

.table .price {
  color: var(--brand);
  font-weight: 600;
}

.table tr.is-selected td {
  background: var(--brand-soft);
}

.focus {
  margin-top: 1rem;
  padding: 1rem 1.25rem;
  border: 1px solid var(--brand-line);
  border-radius: var(--radius);
  background: var(--surface);
}

.focus__title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.6rem;
  margin-bottom: 0.7rem;
  font-size: 14px;
  font-weight: 600;
}

.focus__note {
  color: var(--ink-2);
  font-size: 12.5px;
}
</style>

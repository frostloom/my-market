<script setup lang="ts">
import { computed, ref } from 'vue'
import type { OperationsApi, Product, ReviewDecision } from '../shared/api'
import { ApiError } from '../shared/api'

/**
 * Onboarding → product, in one thin console.
 *
 * <p>The applicant is the verified token's subject, so the form carries only
 * the shop's own facts. Every command sends the version the screen read, so a
 * stale screen loses on the server instead of overwriting.
 *
 * <p>Approval is deliberately absent: the edge service exposes only
 * `POST /api/merchants/applications`, and the approval handler its service
 * layer already implements has no HTTP route yet. A button for it would be a
 * button that can only ever 404, so the console shows the application's id and
 * waits for the operator's action elsewhere.
 */
const props = defineProps<{ api: OperationsApi }>()

const shopName = ref('')
const contactPhone = ref('')
const applicationId = ref<number | null>(null)
const shopId = ref('')
const productName = ref('')
const priceYuan = ref('')
const product = ref<Product | null>(null)
const error = ref('')
const notice = ref('')
const busy = ref(false)

/**
 * A draft needs a shop. The shop is minted by the approval, and this app has no
 * approval route yet, so the merchant enters the shop id it was issued.
 */
const canDraft = computed(() => shopId.value.trim() !== '')

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError ? failure.message : fallback
}

async function apply() {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    applicationId.value = await props.api.applyAsMerchant(shopName.value, contactPhone.value)
    notice.value = `申请已提交（编号 ${applicationId.value}），等待平台审核`
  } catch (failure) {
    error.value = message(failure, '申请提交失败')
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
  } catch (failure) {
    error.value = message(failure, '商品草稿创建失败')
  } finally {
    busy.value = false
  }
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
  } catch (failure) {
    error.value = message(failure, decision === 'APPROVE' ? '审核通过失败' : '驳回失败')
  } finally {
    busy.value = false
  }
}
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
      <h2>店铺</h2>
      <label>
        店铺编号
        <input v-model="shopId" data-test="shop-id" type="text" />
      </label>
      <p v-if="!canDraft" data-test="shop-required">审核通过后填入店铺编号即可上架商品</p>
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

button {
  margin: 0.5rem 0.5rem 0.5rem 0;
}
</style>

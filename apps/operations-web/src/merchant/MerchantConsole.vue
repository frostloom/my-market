<script setup lang="ts">
import { computed, ref } from 'vue'
import type { MerchantApplication, OperationsApi, Product } from '../shared/api'
import { ApiError } from '../shared/api'

/**
 * Onboarding → product, in one thin console.
 *
 * <p>The applicant is the verified token's subject, so the form carries only
 * the shop's own facts. Approval returns the shop id the product draft needs;
 * until then there is no shop and no draft button. Each command sends the
 * version the screen read, so a stale screen loses on the server.
 */
const props = defineProps<{ api: OperationsApi }>()

const shopName = ref('')
const contactPhone = ref('')
const application = ref<MerchantApplication | null>(null)
// 0 means "no shop yet": the approval answer's shop id is a JSON number, and
// a string ref here made the draft send a string the server refuses.
const shopId = ref(0)
const productName = ref('')
const priceYuan = ref('')
const product = ref<Product | null>(null)
const error = ref('')
const busy = ref(false)

const canDraft = computed(() => application.value?.status === 'APPROVED' && shopId.value > 0)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError ? failure.message : fallback
}

async function apply() {
  error.value = ''
  busy.value = true
  try {
    application.value = await props.api.applyAsMerchant(shopName.value, contactPhone.value)
  } catch (failure) {
    error.value = message(failure, '申请提交失败')
  } finally {
    busy.value = false
  }
}

async function approve() {
  if (!application.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    const approved = await props.api.approveApplication(
      application.value.applicationId,
      application.value.version,
    )
    shopId.value = approved.shopId
    // The application's own version moved with the approval; re-read the
    // status from the server's answer rather than assuming it.
    application.value = { ...application.value, status: 'APPROVED', version: application.value.version + 1 }
  } catch (failure) {
    error.value = message(failure, '审核失败')
  } finally {
    busy.value = false
  }
}

async function createProduct() {
  if (!canDraft.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    // The price is entered in yuan and crosses the wire as integer fen.
    const priceCents = Math.round(Number(priceYuan.value) * 100)
    product.value = await props.api.createProductDraft(shopId.value, productName.value, priceCents)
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
  busy.value = true
  try {
    product.value = await props.api.submitProduct(product.value.productId, product.value.version)
  } catch (failure) {
    error.value = message(failure, '提交审核失败')
  } finally {
    busy.value = false
  }
}

async function publishProduct() {
  if (!product.value) {
    return
  }
  error.value = ''
  busy.value = true
  try {
    product.value = await props.api.publishProduct(product.value.productId, product.value.version)
  } catch (failure) {
    error.value = message(failure, '审核失败')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <main class="merchant-console">
    <h1>商家控制台</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>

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

      <p v-if="application" data-test="application">
        {{ application.applicationId }} — {{ application.status }}
      </p>
      <button
        v-if="application && application.status === 'PENDING'"
        type="button"
        data-test="approve"
        :disabled="busy"
        @click="approve"
      >
        通过审核
      </button>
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
        <p>{{ product.productId }} — {{ product.name }} — {{ product.status }}</p>
        <button
          v-if="product.status === 'DRAFT'"
          type="button"
          data-test="submit-product"
          :disabled="busy"
          @click="submitProduct"
        >
          提交审核
        </button>
        <button
          v-if="product.status === 'PENDING_REVIEW'"
          type="button"
          data-test="publish-product"
          :disabled="busy"
          @click="publishProduct"
        >
          审核通过
        </button>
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

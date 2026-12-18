<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import type { CartView, Json } from '@my-market/web-api-client'
import { ErrorNotice, LoadingState, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { operationId } from '../ids'

const router = useRouter()
const cart = ref<CartView | null>(null)
const preview = ref<Record<string, any> | null>(null)
const coupons = ref<Array<Record<string, any>>>([])
const selectedCoupons = ref<number[]>([])
const workspaces = ref<Array<Record<string, any>>>([])
const beneficiaryWorkspaceId = ref<number | undefined>(undefined)
interface AddressView {
  addressId: number
  recipient: string
  phone: string
  province: string
  city: string
  district: string
  detail: string
  label: string
  isDefault: boolean
}
const addresses = ref<AddressView[]>([])
const addressId = ref<number | undefined>(undefined)
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)

async function load() {
  loading.value = true
  error.value = null
  try {
    const [cartView, couponView, addressList] = await Promise.all([
      api.cart(),
      api.coupons().catch(() => ({ coupons: [] as Array<Record<string, any>>, offers: [] })),
      api.addresses().catch(() => [] as unknown as Json[]),
    ])
    cart.value = cartView
    addresses.value = (addressList as unknown as AddressView[]) ?? []
    const preferred = addresses.value.find((address) => address.isDefault) ?? addresses.value[0]
    addressId.value = preferred ? preferred.addressId : undefined
    const held = Array.isArray((couponView as any).coupons) ? (couponView as any).coupons : []
    coupons.value = held.filter((coupon: Record<string, any>) => coupon.status === 'AVAILABLE')
    try {
      workspaces.value = (await api.workspaces()) as unknown as Array<Record<string, any>>
    } catch {
      workspaces.value = []
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function makePreview() {
  if (!cart.value) return
  busy.value = true
  error.value = null
  try {
    preview.value = (await api.checkoutPreview({
      cartVersion: cart.value.cartVersion,
      couponIds: selectedCoupons.value,
      beneficiaryWorkspaceId: beneficiaryWorkspaceId.value,
      addressId: addressId.value,
    })) as Record<string, any>
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function confirm() {
  if (!preview.value) return
  busy.value = true
  error.value = null
  try {
    const order = (await api.checkoutConfirm({
      previewId: Number(preview.value.previewId),
      previewHash: String(preview.value.hash),
      operationId: operationId('checkout'),
    })) as Record<string, any>
    await router.push(`/orders/${order.orderId ?? order.order_id}`)
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">结算</div><h1>确认订单</h1></div>
    <router-link class="btn ghost" to="/cart">返回购物车</router-link>
  </div>
  <ErrorNotice :error="error" />
  <LoadingState v-if="loading" />
  <div v-else-if="cart" class="duo">
    <section class="panel">
      <h3>商品清单</h3>
      <div class="scroll mt">
        <table>
          <thead><tr><th>商品</th><th>数量</th><th>金额</th></tr></thead>
          <tbody>
            <tr v-for="line in cart.lines" :key="line.lineId">
              <td>{{ line.productName }}</td>
              <td>{{ line.quantity }}</td>
              <td>{{ formatMoney(line.unitPriceCents * line.quantity) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="coupons.length" class="mt">
        <h3>选择优惠券</h3>
        <div class="stack mt">
          <label v-for="coupon in coupons" :key="coupon.couponId" class="row">
            <input v-model="selectedCoupons" type="checkbox" :value="Number(coupon.couponId)" />
            <span>{{ coupon.title }}（{{ coupon.couponId }}）</span>
          </label>
        </div>
      </div>
      <div class="mt">
        <h3>收货地址</h3>
        <template v-if="addresses.length">
          <div class="stack mt">
            <label v-for="address in addresses" :key="address.addressId" class="row">
              <input v-model="addressId" type="radio" :value="address.addressId" />
              <span>
                {{ address.recipient }} {{ address.phone }} · {{ address.province }}{{ address.city }}{{ address.district }}{{ address.detail }}
                <small v-if="address.label" class="muted">（{{ address.label }}）</small>
              </span>
            </label>
          </div>
        </template>
        <p v-else class="note">尚未保存收货地址，可在 <router-link to="/account">账户页</router-link> 添加；不选择地址也可下单。</p>
      </div>
      <label v-if="workspaces.length" class="field mt">
        <span>权益受益工作空间</span>
        <select v-model="beneficiaryWorkspaceId">
          <option :value="undefined">默认工作空间</option>
          <option v-for="ws in workspaces" :key="ws.workspace_id ?? ws.workspaceId ?? ws.id" :value="Number(ws.workspace_id ?? ws.workspaceId ?? ws.id)">
            {{ ws.name ?? ws.workspace_name ?? ws.id }}
          </option>
        </select>
      </label>
    </section>
    <aside class="panel" style="margin:0">
      <div class="cap">支付汇总</div>
      <template v-if="preview">
        <div class="row between"><span>商品金额</span><b>{{ formatMoney(Number(preview.payableCents) + Number(preview.discountCents ?? 0)) }}</b></div>
        <div class="row between mt"><span>优惠</span><b>-{{ formatMoney(Number(preview.discountCents ?? 0)) }}</b></div>
        <hr />
        <div class="row between"><span>应付</span><b class="num">{{ formatMoney(Number(preview.payableCents)) }}</b></div>
        <div v-if="preview.shippingAddress" class="mt">
          <small class="muted">收货地址</small>
          <div>{{ preview.shippingAddress.recipient }} {{ preview.shippingAddress.phone }}</div>
          <small>{{ preview.shippingAddress.province }}{{ preview.shippingAddress.city }}{{ preview.shippingAddress.district }}{{ preview.shippingAddress.detail }}</small>
        </div>
        <small>预览有效至 {{ preview.expiresAt }}</small>
        <button class="btn mt" style="width:100%" :disabled="busy" @click="confirm">确认下单</button>
        <button class="btn ghost mt" style="width:100%" :disabled="busy" @click="makePreview">重新预览</button>
      </template>
      <template v-else>
        <p>先用当前购物车生成报价预览，确认价格和优惠后再下单。</p>
        <button class="btn" style="width:100%" :disabled="busy || !cart.lines.length" @click="makePreview">生成预览</button>
      </template>
    </aside>
  </div>
</template>

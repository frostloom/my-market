<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const context = ref<Record<string, any> | null>(null)
const profile = ref<{ email: string; displayName: string; phone: string; avatarUrl: string; version: number }>({
  email: '', displayName: '', phone: '', avatarUrl: '', version: 0,
})
const addresses = ref<Array<Record<string, any>>>([])
const favorites = ref<Array<Record<string, any>>>([])
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const editingAddressId = ref<number | null>(null)
const addressForm = ref({
  recipient: '', phone: '', province: '', city: '', district: '', detail: '', label: '', isDefault: false,
})

async function load() {
  loading.value = true
  error.value = null
  try {
    const [contextView, profileView, addressList, favoriteIds] = await Promise.all([
      api.meContext().catch(() => null),
      api.profile(),
      api.addresses(),
      api.favorites(),
    ])
    context.value = contextView
    profile.value = {
      email: String(profileView.email ?? ''),
      displayName: String(profileView.displayName ?? ''),
      phone: String(profileView.phone ?? ''),
      avatarUrl: String(profileView.avatarUrl ?? ''),
      version: Number(profileView.version ?? 0),
    }
    addresses.value = addressList
    const details = await Promise.all(favoriteIds.map((productId) =>
      api.catalogDetail(productId).catch(() => null) as Promise<Record<string, any> | null>,
    ))
    favorites.value = details.filter((item): item is Record<string, any> => Boolean(item))
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function uploadAvatar(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const uploaded = await api.uploadMedia(file)
    profile.value.avatarUrl = uploaded.url
    message.value = '头像已上传，点击“保存资料”生效'
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
    input.value = ''
  }
}
async function saveProfile() {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const saved = (await api.saveProfile({
      email: profile.value.email,
      displayName: profile.value.displayName,
      phone: profile.value.phone,
      avatarUrl: profile.value.avatarUrl,
      expectedVersion: profile.value.version,
    })) as Record<string, any>
    profile.value = {
      email: String(saved.email ?? ''),
      displayName: String(saved.displayName ?? ''),
      phone: String(saved.phone ?? ''),
      avatarUrl: String(saved.avatarUrl ?? ''),
      version: Number(saved.version ?? profile.value.version + 1),
    }
    message.value = '资料已保存'
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
function resetAddress() {
  editingAddressId.value = null
  addressForm.value = { recipient: '', phone: '', province: '', city: '', district: '', detail: '', label: '', isDefault: false }
}
function editAddress(address: Record<string, any>) {
  editingAddressId.value = Number(address.addressId)
  addressForm.value = {
    recipient: String(address.recipient ?? ''),
    phone: String(address.phone ?? ''),
    province: String(address.province ?? ''),
    city: String(address.city ?? ''),
    district: String(address.district ?? ''),
    detail: String(address.detail ?? ''),
    label: String(address.label ?? ''),
    isDefault: Boolean(address.isDefault),
  }
}
async function saveAddress() {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const body = { ...addressForm.value }
    if (editingAddressId.value) {
      const current = addresses.value.find((item) => Number(item.addressId) === editingAddressId.value)
      await api.updateAddress(editingAddressId.value, { ...body, expectedVersion: Number(current?.version ?? 0) })
      message.value = '地址已更新'
    } else {
      await api.createAddress(body)
      message.value = '地址已添加'
    }
    resetAddress()
    addresses.value = await api.addresses()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function removeAddress(addressId: number) {
  busy.value = true
  error.value = null
  try {
    await api.deleteAddress(addressId)
    addresses.value = await api.addresses()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function removeFavorite(productId: number) {
  error.value = null
  try {
    await api.removeFavorite(productId)
    favorites.value = favorites.value.filter((item) => Number(item.productId) !== productId)
  } catch (caught) {
    error.value = caught
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">个人中心</div><h1>我的资料、地址与收藏</h1></div>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <template v-else>
    <section v-if="context" class="panel">
      <h3>账号上下文</h3>
      <div class="row between mt">
        <span>角色：{{ (context.roles ?? []).join('、') || 'customer' }}</span>
        <span>默认工作空间：{{ context.defaultWorkspaceId ?? '未绑定' }}</span>
      </div>
      <div v-if="context.shops?.length" class="row mt">
        <span v-for="shop in context.shops" :key="shop.shopId" class="note">
          #{{ shop.shopId }} {{ shop.name }}（{{ shop.role }}）
        </span>
      </div>
    </section>

    <section class="panel">
      <h3>个人资料</h3>
      <div class="field-row mt">
        <label class="field"><span>显示名</span><input v-model="profile.displayName" class="input" /></label>
        <label class="field"><span>邮箱</span><input v-model="profile.email" class="input" type="email" /></label>
        <label class="field"><span>手机号</span><input v-model="profile.phone" class="input" /></label>
        <label class="field"><span>头像地址</span><input v-model="profile.avatarUrl" class="input" /></label>
        <label class="field"><span>上传头像</span><input type="file" accept="image/png,image/jpeg,image/webp,image/gif" :disabled="busy" @change="uploadAvatar" /></label>
        <button class="btn" type="button" :disabled="busy" @click="saveProfile">保存资料</button>
      </div>
      <img v-if="profile.avatarUrl" :src="profile.avatarUrl" alt="当前头像" class="avatar-preview mt" />
    </section>

    <section class="panel">
      <div class="row between">
        <h3>收货地址</h3>
        <small class="muted">{{ addresses.length }} 个</small>
      </div>
      <EmptyState v-if="!addresses.length" title="还没有收货地址" hint="在下方填写后添加。" />
      <table v-else class="table mt">
        <thead><tr><th>收件人</th><th>电话</th><th>地址</th><th>标签</th><th>默认</th><th></th></tr></thead>
        <tbody>
          <tr v-for="address in addresses" :key="address.addressId">
            <td>{{ address.recipient }}</td>
            <td>{{ address.phone }}</td>
            <td>{{ address.province }} {{ address.city }} {{ address.district }} {{ address.detail }}</td>
            <td>{{ address.label || '-' }}</td>
            <td><StatusBadge :status="address.isDefault ? 'DEFAULT' : 'NORMAL'" :label="address.isDefault ? '默认' : '普通'" /></td>
            <td>
              <div class="row">
                <button class="btn ghost" type="button" @click="editAddress(address)">编辑</button>
                <button class="btn ghost" type="button" :disabled="busy" @click="removeAddress(Number(address.addressId))">删除</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
      <div class="field-row mt">
        <label class="field"><span>收件人</span><input v-model="addressForm.recipient" class="input" /></label>
        <label class="field"><span>电话</span><input v-model="addressForm.phone" class="input" /></label>
        <label class="field"><span>省</span><input v-model="addressForm.province" class="input" /></label>
        <label class="field"><span>市</span><input v-model="addressForm.city" class="input" /></label>
        <label class="field"><span>区</span><input v-model="addressForm.district" class="input" /></label>
        <label class="field"><span>详细地址</span><input v-model="addressForm.detail" class="input" /></label>
        <label class="field"><span>标签</span><input v-model="addressForm.label" class="input" placeholder="家 / 公司" /></label>
        <label class="row"><input v-model="addressForm.isDefault" type="checkbox" /> <span>设为默认</span></label>
        <button class="btn" type="button" :disabled="busy" @click="saveAddress">
          {{ editingAddressId ? '保存地址' : '添加地址' }}
        </button>
        <button v-if="editingAddressId" class="btn ghost" type="button" @click="resetAddress">取消编辑</button>
      </div>
    </section>

    <section class="panel">
      <h3>我的收藏</h3>
      <EmptyState v-if="!favorites.length" title="还没有收藏商品" hint="在商品详情页点击收藏。" />
      <div v-else class="grid mt" style="--n: 3">
        <article v-for="product in favorites" :key="product.productId" class="panel" style="margin:0">
          <router-link :to="`/products/${product.productId}`"><b>{{ product.name }}</b></router-link>
          <div class="row between mt">
            <span>{{ formatMoney(Number(product.priceCents)) }}</span>
            <button class="btn ghost" type="button" @click="removeFavorite(Number(product.productId))">取消收藏</button>
          </div>
        </article>
      </div>
    </section>
  </template>
</template>

<style scoped>
.avatar-preview {
  width: 72px;
  height: 72px;
  border-radius: 50%;
  object-fit: cover;
  border: 1px solid var(--border, #e5e7eb);
}
</style>

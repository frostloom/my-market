<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'

const templates = ref<Array<Record<string, any>>>([])
const instances = ref<Array<Record<string, any>>>([])
const ledger = ref<Array<Record<string, any>>>([])
const selectedCouponId = ref<number | null>(null)
const filterTemplateId = ref<number | null>(null)
const filterStatus = ref('')
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const form = ref({
  name: '',
  discountYuan: 20,
  perSubjectLimit: 1,
  totalBudget: 100,
  validFrom: '2026-12-18T00:00:00Z',
  validUntil: '2027-12-31T23:59:59Z',
  compensable: false,
})
const totalClaimed = computed(() => templates.value.reduce((sum, item) => sum + Number(item.claimed ?? 0), 0))

async function load() {
  loading.value = true
  error.value = null
  try {
    const [templateList, instanceList] = await Promise.all([
      api.couponTemplates(),
      api.couponInstances({
        templateId: filterTemplateId.value || undefined,
        status: filterStatus.value || undefined,
      }),
    ])
    templates.value = templateList
    instances.value = instanceList
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function createTemplate() {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    await api.createCouponTemplate({
      name: form.value.name,
      discountCents: Math.round(Number(form.value.discountYuan) * 100),
      perSubjectLimit: Number(form.value.perSubjectLimit),
      totalBudget: Number(form.value.totalBudget),
      validFrom: form.value.validFrom,
      validUntil: form.value.validUntil,
      compensable: form.value.compensable,
    })
    message.value = '券模板已创建'
    form.value.name = ''
    await load()
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
async function toggleStatus(template: Record<string, any>) {
  error.value = null
  try {
    await api.changeCouponTemplateStatus(
      Number(template.templateId),
      template.status === 'ACTIVE' ? 'STOPPED' : 'ACTIVE',
    )
    await load()
  } catch (caught) {
    error.value = caught
  }
}
async function showLedger(couponId: number) {
  error.value = null
  selectedCouponId.value = couponId
  try {
    ledger.value = await api.couponLedger(couponId)
  } catch (caught) {
    error.value = caught
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">平台运营</div><h1>优惠券运营</h1></div>
    <button class="btn ghost" type="button" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <div class="row between">
        <h2>券模板</h2>
        <small class="muted">共 {{ templates.length }} 个，已领取 {{ totalClaimed }} 张</small>
      </div>
      <EmptyState v-if="!templates.length" title="还没有券模板" hint="在下方创建第一张优惠券。" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>券模板</th><th>面额</th><th>限领 / 发放</th><th>有效期</th><th>状态</th><th>可补偿</th><th></th></tr></thead>
          <tbody>
            <tr v-for="template in templates" :key="template.templateId">
              <td>#{{ template.templateId }} {{ template.name }}</td>
              <td>{{ formatMoney(Number(template.discountCents)) }}</td>
              <td>{{ template.perSubjectLimit }} / {{ template.claimed }} · {{ template.totalBudget }}</td>
              <td><small>{{ formatDate(template.validFrom) }} ~ {{ formatDate(template.validUntil) }}</small></td>
              <td><StatusBadge :status="template.status" /></td>
              <td>{{ template.compensable ? '是' : '否' }}</td>
              <td><button class="btn ghost" type="button" @click="toggleStatus(template)">{{ template.status === 'ACTIVE' ? '停用' : '启用' }}</button></td>
            </tr>
          </tbody>
        </table>
      </div>
      <h3 class="mt">新建券模板</h3>
      <div class="field-row mt">
        <label class="field"><span>名称</span><input v-model="form.name" class="input" placeholder="满 100 减 20" /></label>
        <label class="field"><span>面额（元）</span><input v-model.number="form.discountYuan" class="input" type="number" min="0" step="0.01" /></label>
        <label class="field"><span>每人限领</span><input v-model.number="form.perSubjectLimit" class="input" type="number" min="1" /></label>
        <label class="field"><span>总发放量</span><input v-model.number="form.totalBudget" class="input" type="number" min="0" /></label>
        <label class="field"><span>开始（ISO）</span><input v-model="form.validFrom" class="input" /></label>
        <label class="field"><span>结束（ISO）</span><input v-model="form.validUntil" class="input" /></label>
        <label class="row"><input v-model="form.compensable" type="checkbox" /> <span>全额退款可补偿</span></label>
        <button class="btn" type="button" :disabled="busy || !form.name.trim()" @click="createTemplate">创建券模板</button>
      </div>
    </section>

    <section class="panel">
      <div class="row between">
        <h2>券实例</h2>
        <div class="row">
          <select v-model="filterTemplateId" aria-label="按模板筛选">
            <option :value="null">全部模板</option>
            <option v-for="template in templates" :key="template.templateId" :value="Number(template.templateId)">
              #{{ template.templateId }} {{ template.name }}
            </option>
          </select>
          <select v-model="filterStatus" aria-label="按状态筛选">
            <option value="">全部状态</option>
            <option value="AVAILABLE">AVAILABLE</option>
            <option value="LOCKED">LOCKED</option>
            <option value="REDEEMED">REDEEMED</option>
            <option value="EXPIRED">EXPIRED</option>
            <option value="VOIDED">VOIDED</option>
          </select>
          <button class="btn ghost" type="button" @click="load">筛选</button>
        </div>
      </div>
      <EmptyState v-if="!instances.length" title="暂无券实例" />
      <div v-else class="scroll mt">
        <table>
          <thead><tr><th>券号</th><th>模板</th><th>领取人</th><th>状态</th><th>到期</th><th></th></tr></thead>
          <tbody>
            <tr v-for="coupon in instances" :key="coupon.couponId">
              <td>#{{ coupon.couponId }}</td>
              <td>#{{ coupon.templateId }}</td>
              <td>{{ coupon.subjectId }}</td>
              <td><StatusBadge :status="coupon.status" /></td>
              <td>{{ formatDate(coupon.expiresAt) }}</td>
              <td><button class="btn ghost" type="button" @click="showLedger(Number(coupon.couponId))">流水</button></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="selectedCouponId && ledger.length" class="mt">
        <h3>券 #{{ selectedCouponId }} 流水</h3>
        <table class="table mt">
          <thead><tr><th>时间</th><th>动作</th><th>操作号</th><th>结算单</th></tr></thead>
          <tbody>
            <tr v-for="entry in ledger" :key="entry.id">
              <td>{{ formatDate(entry.createdAt) }}</td>
              <td>{{ entry.event }}</td>
              <td>{{ entry.operationId || '-' }}</td>
              <td>{{ entry.checkoutId ?? '-' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>

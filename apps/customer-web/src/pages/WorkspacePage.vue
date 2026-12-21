<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { EmptyState, ErrorNotice, LoadingState, StatusBadge, formatDate, formatMoney } from '@my-market/web-ui'
import { api } from '../api'
import { operationId } from '../ids'

const workspaces = ref<Array<Record<string, any>>>([])
const models = ref<Array<Record<string, any>>>([])
const plans = ref<Array<Record<string, any>>>([])
const selected = ref<Record<string, any> | null>(null)
const access = ref<Record<string, any> | null>(null)
const overview = ref<Record<string, any> | null>(null)
const members = ref<Array<Record<string, any>>>([])
const keys = ref<Array<Record<string, any>>>([])
const usage = ref<{ by_actor: Array<Record<string, any>>; by_key: Array<Record<string, any>> }>({ by_actor: [], by_key: [] })
const usageDays = ref(30)
const historyItems = ref<Array<Record<string, any>>>([])
const historySession = ref('')
const historyHasMore = ref(false)
const historyBefore = ref<number | undefined>(undefined)
const messageItems = ref<Array<Record<string, any>>>([])
const messageSession = ref('')
const messageHasMore = ref(false)
const messageBefore = ref<number | undefined>(undefined)
const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const newName = ref('')
const createdKey = ref('')
const memberForm = ref({ subjectId: '', role: 'DEVELOPER' })
const keyName = ref('')
const voucherCode = ref('')
const catalogProducts = ref<Array<Record<string, any>>>([])
const router = useRouter()

const selectedId = computed(() => Number(selected.value?.workspace_id ?? selected.value?.id ?? 0))
const canManageMembers = computed(() => Boolean(access.value?.can_manage_members))
const canManageKeys = computed(() => Boolean(access.value?.can_manage_keys))
const canViewUsage = computed(() => Boolean(access.value?.can_view_usage))
const canViewBilling = computed(() => Boolean(access.value?.can_view_billing))
const canManageBilling = computed(() =>
  access.value?.can_manage_billing === true
  || (access.value?.can_manage_billing === undefined && access.value?.role === 'OWNER'))
const subscription = computed<Record<string, any> | null>(() => overview.value?.subscription ?? null)
const subscriptionAutoRenew = computed(() => Boolean(subscription.value?.AutoRenew ?? subscription.value?.auto_renew))
const subscriptionCycleEnd = computed(() => subscription.value?.CycleEnd ?? subscription.value?.cycle_end ?? null)
const subscriptionPlanName = computed(() => {
  if (!subscription.value) return ''
  const planId = Number(subscription.value.PlanID ?? subscription.value.plan_id ?? 0)
  const matched = plans.value.find((plan) => Number(plan.ID ?? plan.id) === planId)
  return String(matched?.Name ?? matched?.name ?? `套餐 #${planId}`)
})

async function loadEntitlementProducts() {
  if (typeof api.catalog !== 'function') return []
  try {
    const [credits, subscriptions] = await Promise.all([
      api.catalog({ kind: 'CREDIT', limit: 20 }),
      api.catalog({ kind: 'SUBSCRIPTION', limit: 20 }),
    ])
    return [...(credits as Array<Record<string, any>>), ...(subscriptions as Array<Record<string, any>>)]
  } catch {
    return []
  }
}

async function load() {
  loading.value = true
  error.value = null
  try {
    const [workspaceList, modelList, planList, productList] = await Promise.all([
      api.workspaces().catch(() => []),
      api.models().catch(() => []),
      api.plans().catch(() => []),
      loadEntitlementProducts(),
    ])
    workspaces.value = workspaceList as Array<Record<string, any>>
    models.value = modelList as Array<Record<string, any>>
    plans.value = planList as Array<Record<string, any>>
    catalogProducts.value = productList
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function inspect(workspace: Record<string, any>) {
  const previousId = selectedId.value
  selected.value = workspace
  error.value = null
  message.value = ''
  const id = Number(workspace.workspace_id ?? workspace.id)
  if (previousId !== id) createdKey.value = ''
  historySession.value = ''
  messageSession.value = ''
  historyBefore.value = undefined
  messageBefore.value = undefined
  try {
    const [accessData, overviewData, memberList, keyList, usageData] = await Promise.all([
      api.workspaceAccess(id).catch(() => null),
      api.workspaceOverview(id).catch(() => ({})),
      api.workspaceMembers(id).catch(() => []),
      api.workspaceKeys(id).catch(() => []),
      api.workspaceUsage(id, { days: usageDays.value }).catch(() => ({ by_actor: [], by_key: [] })),
    ])
    access.value = accessData as Record<string, any> | null
    const data = overviewData as Record<string, any>
    overview.value = (data.overview as Record<string, any>) ?? data
    members.value = memberList as Array<Record<string, any>>
    keys.value = keyList as Array<Record<string, any>>
    const usageView = usageData as Record<string, any>
    usage.value = {
      by_actor: Array.isArray(usageView.by_actor) ? usageView.by_actor : [],
      by_key: Array.isArray(usageView.by_key) ? usageView.by_key : [],
    }
    if (access.value?.can_use_ai !== false) {
      await Promise.all([loadHistory(false), loadMessageHistory(false)])
    } else {
      historyItems.value = []
      messageItems.value = []
      historyHasMore.value = false
      messageHasMore.value = false
    }
  } catch (caught) {
    error.value = caught
  }
}
async function createWorkspace() {
  if (!newName.value.trim()) return
  error.value = null
  try {
    await api.createWorkspace({ name: newName.value.trim() })
    newName.value = ''
    await load()
  } catch (caught) {
    error.value = caught
  }
}
async function createKey() {
  if (!selectedId.value) return
  error.value = null
  message.value = ''
  try {
    const key = (await api.createWorkspaceKey(selectedId.value, { name: keyName.value.trim() || 'frontend' })) as Record<string, any>
    createdKey.value = String(key.key ?? key.api_key ?? key.secret ?? '已创建')
    keyName.value = ''
    message.value = 'API Key 已创建，请立即保存'
    await inspect(selected.value!)
  } catch (caught) {
    error.value = caught
  }
}
async function toggleKey(key: Record<string, any>) {
  if (!selectedId.value) return
  error.value = null
  try {
    const next = Number(key.status) === 0 ? 1 : 0
    await api.setWorkspaceKeyStatus(selectedId.value, Number(key.id ?? key.api_key_id), next)
    message.value = next === 0 ? 'API Key 已启用' : 'API Key 已停用'
    await inspect(selected.value!)
  } catch (caught) {
    error.value = caught
  }
}
async function revokeKey(key: Record<string, any>) {
  if (!selectedId.value) return
  error.value = null
  try {
    await api.revokeWorkspaceKey(selectedId.value, Number(key.id ?? key.api_key_id))
    message.value = 'API Key 已撤销'
    await inspect(selected.value!)
  } catch (caught) {
    error.value = caught
  }
}
async function addMember() {
  if (!selectedId.value || !memberForm.value.subjectId.trim()) return
  error.value = null
  message.value = ''
  try {
    await api.addWorkspaceMember(selectedId.value, {
      subject_id: memberForm.value.subjectId.trim(),
      role: memberForm.value.role,
    })
    memberForm.value.subjectId = ''
    message.value = '成员已添加'
    await inspect(selected.value!)
  } catch (caught) {
    error.value = caught
  }
}
async function updateMemberRole(member: Record<string, any>, role: string) {
  if (!selectedId.value) return
  error.value = null
  try {
    await api.updateWorkspaceMember(selectedId.value, String(member.subject_id), { role })
    message.value = '成员角色已更新'
    await inspect(selected.value!)
  } catch (caught) {
    error.value = caught
  }
}
async function removeMember(member: Record<string, any>) {
  if (!selectedId.value) return
  error.value = null
  try {
    await api.removeWorkspaceMember(selectedId.value, String(member.subject_id))
    message.value = '成员已移除'
    await inspect(selected.value!)
  } catch (caught) {
    error.value = caught
  }
}
async function changeUsageDays() {
  if (!selectedId.value) return
  error.value = null
  try {
    const usageData = (await api.workspaceUsage(selectedId.value, { days: usageDays.value })) as Record<string, any>
    usage.value = {
      by_actor: Array.isArray(usageData.by_actor) ? usageData.by_actor : [],
      by_key: Array.isArray(usageData.by_key) ? usageData.by_key : [],
    }
  } catch (caught) {
    error.value = caught
  }
}
async function loadHistory(append: boolean) {
  if (!selectedId.value) return
  try {
    const page = (await api.history({
      session_id: historySession.value.trim() || undefined,
      before_id: append ? historyBefore.value : undefined,
      limit: 20,
    }, selectedId.value)) as Record<string, any>
    const items = Array.isArray(page.items) ? page.items : []
    historyItems.value = append ? [...historyItems.value, ...items] : items
    historyHasMore.value = Boolean(page.has_more)
    historyBefore.value = page.next_before_id ? Number(page.next_before_id) : undefined
  } catch (caught) {
    error.value = caught
  }
}
async function loadMessageHistory(append: boolean) {
  if (!selectedId.value) return
  try {
    const page = (await api.messagesHistory({
      session_id: messageSession.value.trim() || undefined,
      before_id: append ? messageBefore.value : undefined,
      limit: 20,
    }, selectedId.value)) as Record<string, any>
    const items = Array.isArray(page.items) ? page.items : []
    messageItems.value = append ? [...messageItems.value, ...items] : items
    messageHasMore.value = Boolean(page.has_more)
    messageBefore.value = page.next_before_id ? Number(page.next_before_id) : undefined
  } catch (caught) {
    error.value = caught
  }
}
function planPriceCents(plan: Record<string, any>): number {
  if (plan.PriceMoney !== undefined) return Number(plan.PriceMoney) * 100
  return Number(plan.price_cent ?? plan.priceCents ?? 0)
}
async function redeemVoucher() {
  if (!selectedId.value || !voucherCode.value.trim()) return
  await run(async () => {
    const result = (await api.redeemWorkspaceVoucher(selectedId.value, voucherCode.value.trim())) as Record<string, any>
    voucherCode.value = ''
    message.value = result.already_redeemed
      ? '该兑换码已兑换到当前工作空间'
      : `兑换成功，当前余额 ${formatMoney(Number(result.balance_cent ?? 0))}`
    if (selected.value) await inspect(selected.value)
  })
}
async function cancelSubscription() {
  if (!selectedId.value) return
  await run(async () => {
    const result = (await api.cancelWorkspaceSubscription(selectedId.value)) as Record<string, any>
    message.value = `已取消 ${result.plan_name ?? '月卡订阅'} 的自动续费，当期有效至 ${formatDate(result.current_cycle_end)}`
    if (selected.value) await inspect(selected.value)
  })
}
async function buyEntitlement(product: Record<string, any>) {
  if (!selectedId.value) return
  await run(async () => {
    await api.addToCart({
      productId: Number(product.productId),
      quantity: 1,
      operationId: operationId('workspace-buy'),
    })
    await router.push({ path: '/checkout', query: { workspaceId: String(selectedId.value) } })
  })
}
function keyStatusLabel(status: unknown): string {
  return Number(status) === 0 ? '启用' : Number(status) === 1 ? '停用' : '已撤销'
}
async function run(task: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  error.value = null
  try {
    await task()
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
    <div><div class="cap">AI 工作台</div><h1>工作空间与用量</h1></div>
    <router-link class="btn ghost" to="/assistant">打开 AI 客服</router-link>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <div class="row between">
        <h3>我的工作空间</h3>
        <div class="row">
          <input v-model="newName" placeholder="新工作空间名称" />
          <button class="btn" :disabled="!newName.trim()" @click="createWorkspace">创建</button>
        </div>
      </div>
      <EmptyState v-if="!workspaces.length" title="还没有 AI 工作空间" hint="创建后可管理成员、API Key 并查看用量。" />
      <div v-else class="grid mt" style="--n: 3">
        <button v-for="ws in workspaces" :key="ws.workspace_id ?? ws.id" class="panel" style="margin:0;text-align:left" @click="inspect(ws)">
          <b>{{ ws.name ?? ws.workspace_name ?? `工作空间 ${ws.id}` }}</b>
          <small>ID {{ ws.workspace_id ?? ws.id }} · {{ ws.kind ?? ws.type ?? 'PERSONAL' }} · {{ ws.role ?? '' }}</small>
        </button>
      </div>
    </section>

    <section v-if="selected" class="panel">
      <div class="row between">
        <h3>{{ selected.name ?? selected.workspace_name ?? `工作空间 ${selectedId}` }}</h3>
        <StatusBadge :status="access?.role || 'PERSONAL'" :label="`角色：${access?.role ?? '—'}`" />
      </div>
      <div v-if="access" class="toolbar mt">
        <span class="note">AI 对话：{{ access.can_use_ai ? '可用' : '不可用' }}</span>
        <span class="note">查看用量：{{ access.can_view_usage ? '可用' : '不可用' }}</span>
        <span class="note">管理成员：{{ access.can_manage_members ? '可用' : '不可用' }}</span>
        <span class="note">管理 Key：{{ access.can_manage_keys ? '可用' : '不可用' }}</span>
      </div>
      <div v-if="canViewBilling" class="mt">
        <h3>费用与权益</h3>
        <div v-if="overview?.balance_cent !== undefined" class="metrics">
          <div class="grid" style="--n: 2">
            <div class="stat"><small>余额</small><div class="num">{{ formatMoney(Number(overview.balance_cent)) }}</div></div>
            <div class="stat"><small>账本余额</small><div class="num">{{ formatMoney(Number(overview.ledger_balance ?? overview.balance_cent)) }}</div></div>
          </div>
        </div>
        <div v-if="subscription" class="panel" style="margin:12px 0">
          <div class="row between">
            <b>当前订阅：{{ subscriptionPlanName }}</b>
            <StatusBadge :status="subscriptionAutoRenew ? 'ACTIVE' : 'CANCELLED'" :label="subscriptionAutoRenew ? '自动续费中' : '已取消续费'" />
          </div>
          <p class="muted mt">
            当期有效至 {{ formatDate(subscriptionCycleEnd) }}
          </p>
          <button v-if="canManageBilling && subscriptionAutoRenew" class="btn ghost" :disabled="busy" @click="cancelSubscription">
            取消订阅续费
          </button>
        </div>
        <p v-else class="muted">当前没有生效中的月卡订阅。</p>
        <div v-if="canManageBilling" class="row mt">
          <input v-model="voucherCode" class="input" placeholder="输入余额兑换码 AGV-..." :disabled="busy" />
          <button class="btn" :disabled="busy || !voucherCode.trim()" @click="redeemVoucher">兑换余额</button>
        </div>
        <p v-else class="note">当前角色仅可查看账单，兑换码与退订由工作空间 OWNER 操作。</p>
        <div class="mt">
          <h4>购买充值或月卡</h4>
          <p v-if="!catalogProducts.length" class="muted">商城暂无上架权益商品。</p>
          <div v-else class="grid mt" style="--n: 2">
            <article v-for="product in catalogProducts" :key="product.productId" class="panel" style="margin:0">
              <b>{{ product.name }}</b>
              <div class="muted">{{ product.entitlementKind === 'SUBSCRIPTION' ? '月卡订阅' : 'AI 余额' }} · {{ formatMoney(Number(product.priceCents)) }}</div>
              <button v-if="canManageBilling" class="btn mt" :disabled="busy" @click="buyEntitlement(product)">购买并结算</button>
            </article>
          </div>
        </div>
      </div>
      <p v-else class="note">当前角色无权查看费用与权益。</p>

      <h3 class="mt">成员</h3>
      <div class="field-row mt">
        <label class="field"><span>成员主体 ID</span><input v-model="memberForm.subjectId" class="input" :disabled="!canManageMembers" /></label>
        <label class="field">
          <span>角色</span>
          <select v-model="memberForm.role" :disabled="!canManageMembers">
            <option value="OWNER">OWNER</option>
            <option value="DEVELOPER">DEVELOPER</option>
            <option value="BILLING_VIEWER">BILLING_VIEWER</option>
          </select>
        </label>
        <button class="btn" :disabled="!canManageMembers || busy || !memberForm.subjectId.trim()" @click="run(addMember)">添加成员</button>
      </div>
      <div class="scroll mt">
        <table>
          <thead><tr><th>主体</th><th>角色</th><th>状态</th><th>加入时间</th><th></th></tr></thead>
          <tbody>
            <tr v-if="!members.length"><td colspan="5" class="muted">暂无成员</td></tr>
            <tr v-for="member in members" :key="member.subject_id">
              <td>{{ member.subject_id }}</td>
              <td>
                <select :value="member.role" :disabled="!canManageMembers || busy" @change="run(() => updateMemberRole(member, ($event.target as HTMLSelectElement).value))">
                  <option value="OWNER">OWNER</option>
                  <option value="DEVELOPER">DEVELOPER</option>
                  <option value="BILLING_VIEWER">BILLING_VIEWER</option>
                </select>
              </td>
              <td><StatusBadge :status="Number(member.status) === 0 ? 'ACTIVE' : 'DISABLED'" :label="Number(member.status) === 0 ? '启用' : '停用'" /></td>
              <td>{{ formatDate(member.created_at) }}</td>
              <td><button class="btn ghost" :disabled="!canManageMembers || busy" @click="run(() => removeMember(member))">移除</button></td>
            </tr>
          </tbody>
        </table>
      </div>

      <h3 class="mt">API Key</h3>
      <div class="row mt">
        <input v-model="keyName" class="input" placeholder="Key 名称" :disabled="!canManageKeys" />
        <button class="btn" :disabled="!canManageKeys || busy" @click="run(createKey)">创建 API Key</button>
      </div>
      <p v-if="createdKey" class="note">新 API Key（只显示一次）：<code>{{ createdKey }}</code></p>
      <div class="scroll mt">
        <table>
          <thead><tr><th>ID</th><th>名称</th><th>前缀</th><th>状态</th><th>创建时间</th><th></th></tr></thead>
          <tbody>
            <tr v-if="!keys.length"><td colspan="6" class="muted">暂无 API Key</td></tr>
            <tr v-for="key in keys" :key="key.id">
              <td>#{{ key.id }}</td>
              <td>{{ key.name }}</td>
              <td><code>{{ key.key_prefix }}</code></td>
              <td><StatusBadge :status="Number(key.status) === 0 ? 'ACTIVE' : 'DISABLED'" :label="keyStatusLabel(key.status)" /></td>
              <td>{{ formatDate(key.created_at) }}</td>
              <td>
                <div class="row">
                  <button class="btn ghost" :disabled="!canManageKeys || busy" @click="run(() => toggleKey(key))">
                    {{ Number(key.status) === 0 ? '停用' : '启用' }}
                  </button>
                  <button class="btn ghost" :disabled="!canManageKeys || busy" @click="run(() => revokeKey(key))">撤销</button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="row between mt">
        <h3>用量统计</h3>
        <select v-model.number="usageDays" aria-label="统计天数" :disabled="!canViewUsage" @change="run(changeUsageDays)">
          <option :value="7">近 7 天</option>
          <option :value="30">近 30 天</option>
          <option :value="90">近 90 天</option>
        </select>
      </div>
      <div v-if="canViewUsage" class="grid mt" style="--n: 2">
        <div>
          <h4>按成员</h4>
          <div class="scroll">
            <table>
              <thead><tr><th>成员</th><th>调用</th><th>输入 token</th><th>输出 token</th><th>费用</th></tr></thead>
              <tbody>
                <tr v-if="!usage.by_actor.length"><td colspan="5" class="muted">暂无用量</td></tr>
                <tr v-for="row in usage.by_actor" :key="row.actor_subject_id">
                  <td>{{ row.actor_subject_id }}</td>
                  <td>{{ row.calls }}</td>
                  <td>{{ row.input_tokens }}</td>
                  <td>{{ row.output_tokens }}</td>
                  <td>{{ formatMoney(Number(row.cost_cent)) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
        <div>
          <h4>按 API Key</h4>
          <div class="scroll">
            <table>
              <thead><tr><th>Key</th><th>调用</th><th>输入 token</th><th>输出 token</th><th>费用</th></tr></thead>
              <tbody>
                <tr v-if="!usage.by_key.length"><td colspan="5" class="muted">暂无用量</td></tr>
                <tr v-for="row in usage.by_key" :key="row.api_key_id">
                  <td>{{ row.name || `#${row.api_key_id}` }}</td>
                  <td>{{ row.calls }}</td>
                  <td>{{ row.input_tokens }}</td>
                  <td>{{ row.output_tokens }}</td>
                  <td>{{ formatMoney(Number(row.cost_cent)) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>
      <p v-else class="note">当前角色无权查看用量明细。</p>

      <h3 class="mt">执行历史</h3>
      <div class="row mt">
        <input v-model="historySession" class="input" placeholder="按会话 ID 过滤" />
        <button class="btn ghost" @click="run(() => loadHistory(false))">查询历史</button>
      </div>
      <div class="scroll mt">
        <table>
          <thead><tr><th>ID</th><th>会话</th><th>工具</th><th>结果</th><th>状态</th><th>时间</th></tr></thead>
          <tbody>
            <tr v-if="!historyItems.length"><td colspan="6" class="muted">暂无执行记录</td></tr>
            <tr v-for="item in historyItems" :key="item.id">
              <td>#{{ item.id }}</td>
              <td>{{ item.session_id }}</td>
              <td><code>{{ item.tool }}</code></td>
              <td>{{ item.result || item.preview || '-' }}</td>
              <td><StatusBadge :status="item.outcome" :label="item.outcome" /></td>
              <td>{{ formatDate(item.created_at) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <button v-if="historyHasMore" class="btn ghost mt" @click="run(() => loadHistory(true))">加载更多历史</button>

      <h3 class="mt">消息归档</h3>
      <div class="row mt">
        <input v-model="messageSession" class="input" placeholder="按会话 ID 过滤" />
        <button class="btn ghost" @click="run(() => loadMessageHistory(false))">查询消息</button>
      </div>
      <div class="scroll mt">
        <table>
          <thead><tr><th>ID</th><th>会话</th><th>角色</th><th>内容</th><th>时间</th></tr></thead>
          <tbody>
            <tr v-if="!messageItems.length"><td colspan="5" class="muted">暂无归档消息</td></tr>
            <tr v-for="item in messageItems" :key="item.id">
              <td>#{{ item.id }}</td>
              <td>{{ item.session_id }}</td>
              <td>{{ item.role === 'user' ? '用户' : '助手' }}</td>
              <td style="white-space:normal">{{ item.content }}</td>
              <td>{{ formatDate(item.created_at) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <button v-if="messageHasMore" class="btn ghost mt" @click="run(() => loadMessageHistory(true))">加载更多消息</button>
    </section>

    <section class="panel">
      <h3>模型与套餐</h3>
      <div class="grid mt" style="--n: 2">
        <div>
          <h4>模型目录</h4>
          <EmptyState v-if="!models.length" title="暂无模型" />
          <ul v-else>
            <li v-for="model in models" :key="model.model_id ?? model.id ?? model.name">{{ model.display_name ?? model.name ?? model.model_id }}</li>
          </ul>
        </div>
        <div>
          <h4>套餐目录</h4>
          <EmptyState v-if="!plans.length" title="暂无套餐" />
          <ul v-else>
            <li v-for="plan in plans" :key="plan.ID ?? plan.id">{{ plan.Name ?? plan.name ?? plan.title }} · {{ formatMoney(planPriceCents(plan)) }}</li>
          </ul>
        </div>
      </div>
    </section>
  </template>
</template>

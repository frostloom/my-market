<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ApiError, MerchantApi, type ShopMember } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { describeFailure } from '../shared/format'

/**
 * The owner's shop roster.
 *
 * <p>Approval creates the OWNER. This page is the only merchant-facing place
 * that adds STAFF, and the server checks MANAGE_SHOP on every read or write.
 */
const props = defineProps<{ api: MerchantApi; shopId: number }>()

const members = ref<ShopMember[]>([])
const loaded = ref(false)
const busy = ref(false)
const error = ref('')
const notice = ref('')
const subjectId = ref('')
const pendingRemoval = ref<string | null>(null)

const ownerCount = computed(() => members.value.filter((member) => member.role === 'OWNER').length)
const staffCount = computed(() => members.value.filter((member) => member.role === 'STAFF').length)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
}

async function load() {
  error.value = ''
  busy.value = true
  try {
    members.value = await props.api.listShopMembers(props.shopId)
    loaded.value = true
  } catch (failure) {
    members.value = []
    loaded.value = false
    error.value = message(failure, '成员加载失败')
  } finally {
    busy.value = false
  }
}

async function add() {
  error.value = ''
  notice.value = ''
  const subject = subjectId.value.trim()
  if (subject === '') {
    error.value = '请填写成员账号'
    return
  }
  busy.value = true
  try {
    await props.api.grantShopMember(props.shopId, subject)
    subjectId.value = ''
    notice.value = `已添加员工：${subject}`
    await load()
  } catch (failure) {
    error.value = message(failure, '添加成员失败')
  } finally {
    busy.value = false
  }
}

function askToRemove(member: ShopMember) {
  error.value = ''
  notice.value = ''
  pendingRemoval.value = member.subjectId
}

async function remove(member: ShopMember) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await props.api.revokeShopMember(props.shopId, member.subjectId)
    pendingRemoval.value = null
    notice.value = `已移除成员：${member.subjectId}`
    await load()
  } catch (failure) {
    error.value = message(failure, '移除成员失败')
  } finally {
    busy.value = false
  }
}

watch(() => props.shopId, load)
onMounted(load)
</script>

<template>
  <div class="members" data-test="members-page">
    <Feedback :error="error" :notice="notice" />

    <div class="head">
      <div>
        <h1>成员管理</h1>
        <p class="section__hint">员工可以维护商品和查看订单，不能修改成员或处理售后。</p>
      </div>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
    </div>

    <section class="section">
      <div class="section__head">
        <h2>添加员工</h2>
        <span class="section__hint">输入对方登录账号的主体 ID</span>
      </div>
      <div class="toolbar">
        <label class="field grow">
          成员账号
          <input
            v-model="subjectId"
            data-test="member-subject"
            type="text"
            autocomplete="off"
            placeholder="Keycloak subject ID"
            @keyup.enter="add"
          />
        </label>
        <span class="role-fixed">
          角色
          <StatusPill label="员工 STAFF" tone="amber" />
        </span>
        <button type="button" class="btn-primary" data-test="add-member" :disabled="busy" @click="add">
          添加员工
        </button>
      </div>
    </section>

    <section class="section">
      <div class="section__head">
        <h2>店铺成员</h2>
        <span v-if="loaded" class="section__hint">
          {{ members.length }} 人 · {{ ownerCount }} 位店主 · {{ staffCount }} 位员工
        </span>
      </div>

      <p v-if="!loaded && !error" class="empty">正在读取店铺成员…</p>

      <div v-else-if="members.length > 0" class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>成员账号</th>
              <th>角色</th>
              <th class="is-actions">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="member in members" :key="member.subjectId" :data-test="`member-${member.subjectId}`">
              <td class="subject">{{ member.subjectId }}</td>
              <td>
                <StatusPill
                  :label="member.role === 'OWNER' ? '店主 OWNER' : '员工 STAFF'"
                  :tone="member.role === 'OWNER' ? 'pine' : 'amber'"
                />
              </td>
              <td class="is-actions">
                <template v-if="member.role === 'STAFF'">
                  <template v-if="pendingRemoval === member.subjectId">
                    <span class="confirm-copy">确认移除？</span>
                    <button
                      type="button"
                      class="btn-danger"
                      :data-test="`confirm-remove-${member.subjectId}`"
                      :disabled="busy"
                      @click="remove(member)"
                    >
                      确认
                    </button>
                    <button
                      type="button"
                      class="btn-quiet"
                      :disabled="busy"
                      @click="pendingRemoval = null"
                    >
                      取消
                    </button>
                  </template>
                  <button
                    v-else
                    type="button"
                    class="btn-quiet danger"
                    :data-test="`remove-${member.subjectId}`"
                    :disabled="busy"
                    @click="askToRemove(member)"
                  >
                    移除
                  </button>
                </template>
                <span v-else class="hint">店主由平台审核开通</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

<style scoped>
.members {
  max-width: 64rem;
}

.head {
  display: flex;
  align-items: flex-start;
  gap: 1rem;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 650;
}

.head .btn-quiet {
  margin-left: auto;
}

.grow {
  flex: 1 1 22rem;
}

.role-fixed {
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  color: var(--ink-3);
  font-size: 12px;
}

.subject {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 12.5px;
}

.confirm-copy {
  margin-right: 0.5rem;
  color: var(--ink-3);
  font-size: 12px;
}

.btn-danger {
  min-height: 32px;
  margin-right: 0.4rem;
  padding: 0.35rem 0.7rem;
  border: 1px solid var(--seal, #b13a2f);
  border-radius: 7px;
  background: var(--seal, #b13a2f);
  color: #fff;
  cursor: pointer;
}

.btn-quiet.danger {
  color: var(--seal, #b13a2f);
}
</style>

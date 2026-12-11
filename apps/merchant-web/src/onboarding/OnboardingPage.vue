<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError, MerchantApi, type MerchantApplication } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { describeFailure } from '../shared/format'

/**
 * The merchant's own onboarding screen.
 *
 * <p>Shown in place of the shop screens while the merchant runs no shop. Three
 * states, and the console cannot tell them apart from the shop list — all three
 * leave it empty:
 *
 * <ul>
 *   <li>never applied: the form;</li>
 *   <li>PENDING: "审核中", and no form — a second application is a 409, because
 *       one subject holds at most one pending application;</li>
 *   <li>REJECTED: the platform turned it down, and the form is offered again —
 *       the row the rejection freed is what makes resubmitting legal.</li>
 * </ul>
 *
 * <p>The applicant is never named in a request. The read is scoped by the
 * verified subject on the server, and the POST takes the subject from the
 * token too.
 */
const props = defineProps<{ api: MerchantApi }>()

/** Emitted after a submit or a refresh, so the shell re-reads the shop list. */
const emit = defineEmits<{ changed: [] }>()

const STATUS_TONES: Record<MerchantApplication['status'], 'seal' | 'amber' | 'pine' | 'slate'> = {
  PENDING: 'amber',
  APPROVED: 'pine',
  REJECTED: 'slate',
}

const STATUS_LABELS: Record<MerchantApplication['status'], string> = {
  PENDING: '审核中',
  APPROVED: '已通过',
  REJECTED: '未通过',
}

const application = ref<MerchantApplication | null>(null)
/** Whether the read has answered. Until then the form must not flash. */
const loaded = ref(false)
const error = ref('')
const notice = ref('')
const busy = ref(false)

const shopName = ref('')
const contactPhone = ref('')

/**
 * The form is offered when there is nothing pending.
 *
 * <p>APPROVED also offers nothing: the merchant has a shop, and this page is
 * only rendered while none is visible — which means the shop read has not
 * caught up yet, not that another application is wanted.
 */
const formVisible = computed(
  () => application.value === null || application.value.status === 'REJECTED',
)

function message(failure: unknown, fallback: string): string {
  return failure instanceof ApiError
    ? describeFailure(failure.status, failure.message)
    : fallback
}

async function load() {
  error.value = ''
  try {
    application.value = await props.api.myApplication()
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = message(failure, '开店申请加载失败')
  }
}

async function submit() {
  error.value = ''
  notice.value = ''
  if (shopName.value.trim() === '') {
    error.value = '请填写店铺名称'
    return
  }
  if (contactPhone.value.trim() === '') {
    error.value = '请填写联系电话'
    return
  }
  busy.value = true
  try {
    await props.api.applyAsMerchant(shopName.value.trim(), contactPhone.value.trim())
    shopName.value = ''
    contactPhone.value = ''
    notice.value = '申请已提交，等待平台审核'
    await load()
    emit('changed')
  } catch (failure) {
    // A 409 means an application is already pending — the read was stale or a
    // second tab submitted first. Reload before setting the banner: load()
    // clears it, so the refusal is written after.
    if (failure instanceof ApiError && failure.status === 409) {
      await load()
    }
    error.value = message(failure, '开店申请提交失败')
  } finally {
    busy.value = false
  }
}

onMounted(load)

/**
 * Refreshes on demand.
 *
 * <p>The application is decided on the platform's side, so a merchant sitting
 * on this screen after approval has no way to learn it happened except this
 * button — the shell is told to re-read the shops with it.
 */
async function refresh() {
  await load()
  emit('changed')
}

defineExpose({ refresh })
</script>

<template>
  <div class="onboarding">
    <Feedback :error="error" :notice="notice" />

    <p v-if="!loaded && !error" class="empty">正在读取你的开店申请…</p>

    <template v-else-if="loaded">
      <section v-if="application" class="section status-card" data-test="application-status">
        <div class="section__head">
          <h2>开店申请</h2>
          <StatusPill
            :label="STATUS_LABELS[application.status]"
            :tone="STATUS_TONES[application.status]"
          />
          <button
            type="button"
            class="btn-quiet refresh"
            data-test="refresh-application"
            :disabled="busy"
            @click="refresh"
          >
            刷新状态
          </button>
        </div>
        <dl class="facts">
          <div class="fact">
            <dt>申请编号</dt>
            <dd class="num">{{ application.applicationId }}</dd>
          </div>
          <div class="fact">
            <dt>店铺名称</dt>
            <dd>{{ application.shopName }}</dd>
          </div>
          <div class="fact">
            <dt>联系电话</dt>
            <dd class="num">{{ application.contactPhone }}</dd>
          </div>
        </dl>
        <p v-if="application.status === 'PENDING'" class="status-note" data-test="status-pending">
          平台正在审核，通过后店铺会自动出现在这里。
        </p>
        <p v-else-if="application.status === 'REJECTED'" class="status-note" data-test="status-rejected">
          这次申请没有通过。可以核对店铺信息后重新提交。
        </p>
        <!--
          APPROVED and still here means the shop list has not caught up. The
          form stays hidden: the merchant already has a shop, and a second
          application is not the answer to a stale read.
        -->
        <p v-else class="status-note" data-test="status-approved">
          店铺已开通。如果这里还看不到店铺，请刷新页面；仍然看不到请联系平台。
        </p>
      </section>

      <section v-if="formVisible" class="section" data-test="application-form">
        <div class="section__head">
          <h2>{{ application?.status === 'REJECTED' ? '重新提交申请' : '提交开店申请' }}</h2>
          <span class="section__hint">申请人身份来自登录账号</span>
        </div>
        <div class="toolbar">
          <label class="field grow">
            店铺名称
            <input v-model="shopName" data-test="application-shop" type="text" placeholder="例如：林记百货" />
          </label>
          <label class="field grow">
            联系电话
            <input v-model="contactPhone" data-test="application-phone" type="tel" placeholder="13800000000" />
          </label>
          <button
            type="button"
            class="btn-primary"
            data-test="submit-application"
            :disabled="busy"
            @click="submit"
          >
            提交申请
          </button>
        </div>
        <p class="section__hint form-hint">
          同一账号同时只能有一份待审核的申请；被驳回后可以修改信息重新提交。
        </p>
      </section>
    </template>
  </div>
</template>

<style scoped>
.onboarding {
  max-width: 52rem;
}

.grow {
  flex: 1 1 16rem;
}

.form-hint {
  margin-top: 0.6rem;
}

/* The status is the reason the merchant is here; the refresh sits beside it. */
.refresh {
  margin-left: auto;
}

.facts {
  display: flex;
  flex-wrap: wrap;
  gap: 1.25rem 2.5rem;
  margin: 0;
}

.fact {
  display: grid;
  gap: 0.15rem;
}

.fact dt {
  color: var(--ink-3);
  font-size: 11.5px;
}

.fact dd {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}

.status-note {
  margin-top: 0.9rem;
  color: var(--ink-2);
  font-size: 13px;
}
</style>

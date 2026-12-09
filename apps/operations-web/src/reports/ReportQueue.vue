<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import {
  REPORT_STATUS_LABELS,
  actionReport,
  claimReport,
  closeReport,
  listOpenReports,
  rejectReport,
  reportTimeline,
  type Report,
  type ReportAudit,
} from './reports'

/**
 * The platform's report queue.
 *
 * <p>Each case names the content it is about by an evidence reference captured
 * when it was filed, not the live row: an edit after the report must not change
 * what the operator judges. The page shows the reference so the operator can
 * follow it.
 *
 * <p>The commands follow the state machine and the page offers only the ones
 * the current state allows. An operator who also owns the reported shop is
 * refused by the server — the seller cannot judge a complaint about itself —
 * and the page shows that refusal rather than retrying.
 */
const props = defineProps<{ api: OperationsApi }>()

const reports = ref<Report[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const detail = ref('')
const timeline = ref<ReportAudit[]>([])
const timelineFor = ref<number | null>(null)
/** Whether the queue read has answered. An unreachable queue is not empty. */
const loaded = ref(false)

async function load() {
  error.value = ''
  busy.value = true
  try {
    reports.value = await listOpenReports(props.api)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError ? failure.message : '举报队列加载失败'
  } finally {
    busy.value = false
  }
}

async function run(command: () => Promise<Report>, done: string) {
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    await command()
    notice.value = done
    detail.value = ''
    await load()
    if (timelineFor.value !== null) {
      timeline.value = await reportTimeline(props.api, timelineFor.value)
    }
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '操作失败'
  } finally {
    busy.value = false
  }
}

async function showTimeline(report: Report) {
  error.value = ''
  busy.value = true
  try {
    timelineFor.value = report.reportId
    timeline.value = await reportTimeline(props.api, report.reportId)
  } catch (failure) {
    error.value = failure instanceof ApiError ? failure.message : '时间线加载失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <main class="reports">
    <h1>举报治理</h1>

    <p v-if="error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" data-test="notice">{{ notice }}</p>

    <label class="detail">
      处置说明（驳回时填写）
      <input v-model="detail" data-test="detail" />
    </label>

    <p v-if="loaded && reports.length === 0 && !busy" data-test="no-reports">暂无待处理举报</p>

    <ul>
      <li v-for="report in reports" :key="report.reportId" data-test="report">
        <span data-test="report-id">{{ report.reportId }}</span>
        <span data-test="target">{{ report.targetType }} {{ report.targetId }}</span>
        <span data-test="shop">店铺 {{ report.shopId }}</span>
        <span data-test="reason">{{ report.reason }}</span>
        <span data-test="evidence">{{ report.evidenceRef }}</span>
        <span data-test="status">{{ REPORT_STATUS_LABELS[report.status] ?? report.status }}</span>

        <button
          v-if="report.status === 'submitted'"
          type="button"
          :data-test="`claim-${report.reportId}`"
          :disabled="busy"
          @click="run(() => claimReport(props.api, report.reportId), `举报 ${report.reportId} 已受理`)"
        >
          受理
        </button>
        <template v-if="report.status === 'in_review'">
          <button
            type="button"
            :data-test="`action-${report.reportId}`"
            :disabled="busy"
            @click="run(() => actionReport(props.api, report.reportId, detail), `举报 ${report.reportId} 已处置`)"
          >
            处置
          </button>
          <button
            type="button"
            :data-test="`reject-${report.reportId}`"
            :disabled="busy"
            @click="run(() => rejectReport(props.api, report.reportId, detail), `举报 ${report.reportId} 已驳回`)"
          >
            驳回
          </button>
        </template>
        <button
          v-if="report.status === 'actioned' || report.status === 'rejected' || report.status === 'appealed'"
          type="button"
          :data-test="`close-${report.reportId}`"
          :disabled="busy"
          @click="run(() => closeReport(props.api, report.reportId), `举报 ${report.reportId} 已关闭`)"
        >
          关闭
        </button>
        <button
          type="button"
          :data-test="`timeline-${report.reportId}`"
          :disabled="busy"
          @click="showTimeline(report)"
        >
          时间线
        </button>
      </li>
    </ul>

    <section v-if="timelineFor !== null" data-test="timeline">
      <h2>举报 {{ timelineFor }} 时间线</h2>
      <ol>
        <li v-for="(entry, index) in timeline" :key="index" data-test="entry">
          <span data-test="entry-action">{{ entry.action }}</span>
          <span data-test="entry-actor">{{ entry.actor }}</span>
          <span v-if="entry.detail" data-test="entry-detail">{{ entry.detail }}</span>
        </li>
      </ol>
    </section>
  </main>
</template>

<style scoped>
.reports {
  max-width: 56rem;
  margin: 0 auto;
  padding: 2rem 1rem;
  font-family: system-ui, sans-serif;
}

.detail {
  display: grid;
  gap: 0.25rem;
  margin-bottom: 1.5rem;
}

ul {
  list-style: none;
  padding: 0;
}

li {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
  align-items: center;
  padding: 0.5rem 0;
  border-bottom: 1px solid #eee;
}
</style>

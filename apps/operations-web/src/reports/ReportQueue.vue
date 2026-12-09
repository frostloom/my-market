<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError, type OperationsApi } from '../shared/api'
import Feedback from '../shared/Feedback.vue'
import StatusPill from '../shared/StatusPill.vue'
import { timestamp, describeFailure } from '../shared/format'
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
 *
 * <p>One detail field serves the whole queue. That is deliberate: the operator
 * writes the decision once, then claims, actions or rejects, and the field is
 * cleared only after the server accepts it.
 */
const props = defineProps<{ api: OperationsApi }>()

const TONES: Record<string, 'seal' | 'amber' | 'pine' | 'slate'> = {
  submitted: 'seal',
  in_review: 'amber',
  appealed: 'amber',
  actioned: 'pine',
  rejected: 'slate',
  closed: 'slate',
}

const reports = ref<Report[]>([])
const error = ref('')
const notice = ref('')
const busy = ref(false)
const detail = ref('')
const timeline = ref<ReportAudit[]>([])
const timelineFor = ref<number | null>(null)
/** Whether the queue read has answered. An unreachable queue is not empty. */
const loaded = ref(false)

const needsDetail = computed(() =>
  reports.value.some((report) => report.status === 'in_review'),
)

async function load() {
  error.value = ''
  busy.value = true
  try {
    reports.value = await listOpenReports(props.api)
    loaded.value = true
  } catch (failure) {
    loaded.value = false
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '举报队列加载失败'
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
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '操作失败'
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
    error.value = failure instanceof ApiError
      ? describeFailure(failure.status, failure.message)
      : '时间线加载失败'
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="reports">
    <Feedback :error="error" :notice="notice" />

    <div class="toolbar">
      <label class="field detail">
        处置说明
        <input v-model="detail" data-test="detail" placeholder="驳回或处置时填写，写入时间线" />
      </label>
      <button type="button" class="btn-quiet" :disabled="busy" @click="load">刷新</button>
      <span v-if="needsDetail" class="hint">有 {{ reports.filter((r) => r.status === 'in_review').length }} 个处理中的举报需要处置说明。</span>
    </div>

    <p v-if="loaded && reports.length === 0 && !busy" class="empty" data-test="no-reports">
      暂无待处理举报
      <span class="empty__hint">新举报会出现在这里，按提交时间排序。</span>
    </p>

    <div v-else-if="reports.length > 0" class="table-wrap">
      <table class="table">
        <thead>
          <tr>
            <th>编号</th>
            <th>对象</th>
            <th>店铺</th>
            <th>理由与证据</th>
            <th>状态</th>
            <th class="is-actions">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="report in reports" :key="report.reportId" data-test="report">
            <td class="num" data-test="report-id">{{ report.reportId }}</td>
            <td data-test="target">
              <span class="target__kind">{{ report.targetType }}</span>
              <span class="num">{{ report.targetId }}</span>
            </td>
            <td class="num" data-test="shop">{{ report.shopId }}</td>
            <td class="is-wrap" data-test="reason">
              {{ report.reason }}
              <span class="num evidence" data-test="evidence">{{ report.evidenceRef }}</span>
            </td>
            <td data-test="status">
              <StatusPill
                :label="REPORT_STATUS_LABELS[report.status] ?? report.status"
                :tone="TONES[report.status] ?? 'slate'"
              />
            </td>
            <td class="is-actions">
              <button
                v-if="report.status === 'submitted'"
                type="button"
                class="btn-primary"
                :data-test="`claim-${report.reportId}`"
                :disabled="busy"
                @click="run(() => claimReport(props.api, report.reportId), `举报 ${report.reportId} 已受理`)"
              >
                受理
              </button>
              <template v-if="report.status === 'in_review'">
                <button
                  type="button"
                  class="btn-primary"
                  :data-test="`action-${report.reportId}`"
                  :disabled="busy"
                  @click="run(() => actionReport(props.api, report.reportId, detail), `举报 ${report.reportId} 已处置`)"
                >
                  处置
                </button>
                <button
                  type="button"
                  class="btn-quiet is-seal"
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
                class="btn-quiet"
                :data-test="`close-${report.reportId}`"
                :disabled="busy"
                @click="run(() => closeReport(props.api, report.reportId), `举报 ${report.reportId} 已关闭`)"
              >
                关闭
              </button>
              <button
                type="button"
                class="btn-quiet"
                :data-test="`timeline-${report.reportId}`"
                :disabled="busy"
                @click="showTimeline(report)"
              >
                时间线
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <section v-if="timelineFor !== null" class="section" data-test="timeline">
      <div class="section__head">
        <h2>举报 {{ timelineFor }} 时间线</h2>
        <span class="section__hint">从受理到关闭的每一步，只读</span>
      </div>
      <ol v-if="timeline.length > 0" class="timeline">
        <li v-for="(entry, index) in timeline" :key="index" class="timeline__item" data-test="entry">
          <span class="timeline__dot" aria-hidden="true" />
          <div>
            <p class="timeline__action">
              <span class="num" data-test="entry-action">{{ entry.action }}</span>
              <span class="timeline__actor" data-test="entry-actor">{{ entry.actor }}</span>
            </p>
            <p v-if="entry.detail" class="timeline__detail" data-test="entry-detail">{{ entry.detail }}</p>
          </div>
        </li>
      </ol>
      <p v-else class="empty">这个举报还没有操作记录。</p>
    </section>
  </div>
</template>

<style scoped>
.reports {
  max-width: 72rem;
}

.detail {
  flex: 1 1 22rem;
}

.hint {
  padding-bottom: 0.6rem;
  color: var(--amber);
  font-size: 12px;
}

.target__kind {
  margin-right: 0.4rem;
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.04em;
}

/*
 * The evidence reference sits under the reason, in the same cell: it is a
 * caption on the complaint, not a column of its own. As its own column it was
 * a path with no spaces, which set the table's minimum width and pushed the
 * action buttons past the right edge.
 */
.evidence {
  display: block;
  margin-top: 0.2rem;
  color: var(--ink-3);
  font-size: 11.5px;
  word-break: break-all;
}

.timeline {
  margin: 0;
  padding: 0.25rem 0 0.25rem 0.25rem;
  list-style: none;
  border-left: 1px solid var(--rule-strong);
}

.timeline__item {
  position: relative;
  display: flex;
  gap: 0.75rem;
  padding: 0.35rem 0 0.85rem 0.9rem;
}

.timeline__dot {
  position: absolute;
  left: -3.5px;
  top: 0.55rem;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--ink-3);
}

.timeline__action {
  display: flex;
  flex-wrap: wrap;
  gap: 0.6rem;
  font-size: 13px;
}

.timeline__actor {
  color: var(--ink-3);
  font-size: 12px;
}

.timeline__detail {
  margin-top: 0.15rem;
  color: var(--ink-2);
  font-size: 12.5px;
}
</style>

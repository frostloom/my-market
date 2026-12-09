/**
 * Report adjudication for the operations app.
 *
 * <p>Three audiences share one resource, and the page keeps them apart: a buyer
 * files a report and reads their own cases; the platform reads the open queue
 * and claims, decides, rejects and closes; the reporter appeals. The page never
 * sends a subject — the reporter is the token — and never names a shop for a
 * command, because the shop is part of the report's own row.
 *
 * <p>The evidence reference is shown, not hidden: it names the version of the
 * content the reporter saw, and it is what an operator judges. Reading the live
 * row instead would judge text nobody reported.
 */
import { OperationsApi } from '../shared/api'

export type ReportStatus =
  | 'submitted'
  | 'in_review'
  | 'actioned'
  | 'rejected'
  | 'appealed'
  | 'closed'

/** The two kinds of content a report may name. */
export type ReportTarget = 'REVIEW' | 'MESSAGE'

export interface Report {
  reportId: number
  targetType: ReportTarget
  targetId: number
  shopId: number
  reason: string
  evidenceRef: string
  status: ReportStatus
}

/** One audit entry in a case's timeline. */
export interface ReportAudit {
  actor: string
  action: string
  detail: string | null
}

/**
 * Files a report against a review or a message.
 *
 * <p>{@code contentVersion} is the version the reporter saw; the server refuses
 * one that is not the stored version rather than capturing different content.
 * {@code operationId} is the command key: a retried submit returns the case it
 * already opened.
 */
export async function fileReport(
  api: OperationsApi,
  targetType: ReportTarget,
  targetId: number,
  shopId: number,
  reason: string,
  contentVersion: number,
  operationId: string = crypto.randomUUID(),
): Promise<Report> {
  return api.post<Report>('/api/reports', {
    targetType,
    targetId,
    shopId,
    reason,
    contentVersion,
    operationId,
  })
}

/** The caller's own cases, every status. */
export async function listMyReports(api: OperationsApi): Promise<Report[]> {
  return (await api.get<Report[]>('/api/reports/me')) ?? []
}

/**
 * The platform's open queue: every case that is not closed.
 *
 * <p>Operators only. A closed case is not work; an appealed one is.
 */
export async function listOpenReports(api: OperationsApi): Promise<Report[]> {
  return (await api.get<Report[]>('/api/reports/queue')) ?? []
}

/** The platform claims a case for review. */
export async function claimReport(api: OperationsApi, reportId: number): Promise<Report> {
  return api.post<Report>(`/api/reports/${reportId}/claim`)
}

/** Records an actioned decision. */
export async function actionReport(
  api: OperationsApi,
  reportId: number,
  detail: string,
): Promise<Report> {
  return api.post<Report>(`/api/reports/${reportId}/action`, { detail })
}

/** Records a rejection. */
export async function rejectReport(
  api: OperationsApi,
  reportId: number,
  detail: string,
): Promise<Report> {
  return api.post<Report>(`/api/reports/${reportId}/reject`, { detail })
}

/** Appeals a decided case. The reporter only. */
export async function appealReport(
  api: OperationsApi,
  reportId: number,
  detail: string,
): Promise<Report> {
  return api.post<Report>(`/api/reports/${reportId}/appeal`, { detail })
}

/** Closes a case. Platform only, excluding the reported shop. */
export async function closeReport(api: OperationsApi, reportId: number): Promise<Report> {
  return api.post<Report>(`/api/reports/${reportId}/close`)
}

/** A case's audit trail, oldest first. */
export async function reportTimeline(
  api: OperationsApi,
  reportId: number,
): Promise<ReportAudit[]> {
  return (await api.get<ReportAudit[]>(`/api/reports/${reportId}/timeline`)) ?? []
}

/** The labels the queue shows. An unknown status is shown as its raw value. */
export const REPORT_STATUS_LABELS: Record<string, string> = {
  submitted: '待处理',
  in_review: '处理中',
  actioned: '已处置',
  rejected: '已驳回',
  appealed: '申诉中',
  closed: '已关闭',
}

export { default as StatusBadge } from './StatusBadge.vue'
export { default as ErrorNotice } from './ErrorNotice.vue'
export { default as LoadingState } from './LoadingState.vue'
export { default as EmptyState } from './EmptyState.vue'
export { default as PageHeader } from './PageHeader.vue'
export function formatMoney(cents: number): string {
  const sign = cents < 0 ? '-' : ''
  const abs = Math.abs(Number.isFinite(cents) ? cents : 0)
  return `${sign}¥${(abs / 100).toFixed(2)}`
}

export function formatDate(value: unknown): string {
  if (!value) return '-'
  const date = new Date(String(value))
  if (Number.isNaN(date.getTime())) return String(value)
  return date.toLocaleString('zh-CN', { hour12: false })
}

export function errorMessage(error: unknown): string {
  if (!error) return ''
  if (typeof error === 'string') return error
  if (error instanceof Error) return error.message
  const candidate = error as { message?: unknown }
  return typeof candidate.message === 'string' ? candidate.message : '请求失败'
}

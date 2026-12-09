/**
 * How the console renders money, figures and instants.
 *
 * <p>Every screen formats the same way, so a price in the product list and a
 * price in the fulfilment queue read identically. The money format is plain
 * yuan with two decimals — no thousands separators, because the domain's
 * numbers are compared in columns and a separator is one more thing to strip
 * when reconciling.
 */

/** Cents to yuan, two decimals: 29900 -> "299.00". */
export function money(cents: number): string {
  return (cents / 100).toFixed(2)
}

/**
 * A server refusal, as a sentence an operator can act on.
 *
 * <p>The shared transport falls back to "<path> → <status>" when a response
 * carries no JSON error — which is what a dev proxy produces when the Java
 * service is not running. That string is useful to a developer and useless to
 * an operator, so it is replaced; a domain message is passed through untouched,
 * because it is the server's own diagnosis and usually says exactly what to do.
 *
 * <p>401 and 403 are not rewritten either: the server chooses those messages
 * ("only a platform operator may …") and they are more specific than anything
 * this function could say.
 */
export function describeFailure(status: number, message: string): string {
  if (status === 0 || status === 502 || status === 503 || status === 504) {
    return '服务暂时不可用，请确认后端已启动后重试。'
  }
  if (/^\/.+\s→\s\d{3}$/.test(message)) {
    return `请求失败（HTTP ${status}），请稍后重试。`
  }
  return message
}

/** A count with no grouping, so a column of ids and counts stays aligned. */
export function count(value: number): string {
  return String(value)
}

/**
 * An ISO instant as local date and time.
 *
 * <p>The queue shows when a unit last ran; a bare ISO string makes an operator
 * convert a UTC offset in their head. An unparseable value is shown as-is
 * rather than as "Invalid Date".
 */
export function timestamp(iso: string | null | undefined): string {
  if (!iso) {
    return '—'
  }
  const at = new Date(iso)
  if (Number.isNaN(at.getTime())) {
    return iso
  }
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())} ${pad(at.getHours())}:${pad(at.getMinutes())}`
}

export const BEHAVIOR_CATALOG = {
  ProductExposed: ['exposure_id', 'product_id', 'shop_id', 'merchant_id'],
  PageViewed: ['page_view_id', 'page_route'],
  SearchPerformed: ['search_id', 'result_count'],
  ProductClicked: ['click_id', 'exposure_id', 'product_id', 'shop_id', 'merchant_id'],
  CouponOfferExposed: ['exposure_id', 'coupon_template_id', 'shop_id'],
  ConversationOpened: ['open_observation_id', 'conversation_id'],
  ConversationMessageSent: ['message_observation_id', 'conversation_id'],
} as const

export type BehaviorType = keyof typeof BEHAVIOR_CATALOG
export type BehaviorPayload = Record<string, string | number | boolean>

export interface BehaviorEvent {
  event_id: string
  type: BehaviorType
  occurred_at: string
  payload: BehaviorPayload
  consent: boolean
}

export interface TelemetryOptions {
  endpoint?: string
  getToken: () => string | null | undefined | Promise<string | null | undefined>
  fetchImpl?: typeof fetch
  now?: () => Date
}

export function newEventId(prefix = 'evt'): string {
  const random = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(16).slice(2)}`
  return `${prefix}_${random}`
}

export function validateBehaviorEvent(event: BehaviorEvent): string[] {
  const errors: string[] = []
  if (!event.event_id) errors.push('event_id is required')
  const allowed = BEHAVIOR_CATALOG[event.type]
  if (!allowed) {
    errors.push(`unknown behavior type: ${String(event.type)}`)
    return errors
  }
  for (const field of allowed) {
    if (event.payload[field] === undefined || event.payload[field] === '') errors.push(`missing ${field}`)
  }
  for (const field of Object.keys(event.payload)) {
    if (!(allowed as readonly string[]).includes(field)) errors.push(`forbidden field ${field}`)
  }
  return errors
}

export function createBehaviorEvent(type: BehaviorType, payload: BehaviorPayload, consent: boolean): BehaviorEvent {
  return {
    event_id: newEventId(type.toLowerCase()),
    type,
    occurred_at: new Date().toISOString(),
    payload,
    consent,
  }
}

export function createTelemetry(options: TelemetryOptions) {
  const endpoint = options.endpoint ?? '/api/events'
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  let consent = false

  return {
    setConsent(value: boolean) {
      consent = value
    },
    hasConsent(): boolean {
      return consent
    },
    track(type: BehaviorType, payload: BehaviorPayload): BehaviorEvent | null {
      if (!consent) return null
      const event = createBehaviorEvent(type, payload, true)
      if (validateBehaviorEvent(event).length) return null
      return event
    },
    async send(events: BehaviorEvent[]): Promise<{ accepted: number; buffered: number; dropped: number }> {
      const safe = events.filter((event) => event.consent && validateBehaviorEvent(event).length === 0)
      if (!safe.length) return { accepted: 0, buffered: 0, dropped: 0 }
      const token = await options.getToken()
      if (!token) return { accepted: 0, buffered: 0, dropped: safe.length }
      const response = await fetchImpl(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
        body: JSON.stringify({ events: safe }),
      })
      if (!response.ok) throw new Error(`behavior collector failed: ${response.status}`)
      return (await response.json()) as { accepted: number; buffered: number; dropped: number }
    },
  }
}

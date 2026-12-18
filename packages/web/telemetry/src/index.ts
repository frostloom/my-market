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
export type DomainOwner =
  | 'commerce/trade'
  | 'commerce/marketing'
  | 'commerce/messaging'

const DOMAIN_OWNER: Record<BehaviorType, DomainOwner> = {
  ProductExposed: 'commerce/trade',
  PageViewed: 'commerce/trade',
  SearchPerformed: 'commerce/trade',
  ProductClicked: 'commerce/trade',
  CouponOfferExposed: 'commerce/marketing',
  ConversationOpened: 'commerce/messaging',
  ConversationMessageSent: 'commerce/messaging',
}

const PRIMARY_ID: Record<BehaviorType, string> = {
  ProductExposed: 'exposure_id',
  PageViewed: 'page_view_id',
  SearchPerformed: 'search_id',
  ProductClicked: 'click_id',
  CouponOfferExposed: 'exposure_id',
  ConversationOpened: 'open_observation_id',
  ConversationMessageSent: 'message_observation_id',
}

const OPTIONAL_FIELDS: Partial<Record<BehaviorType, readonly string[]>> = {
  ProductExposed: ['recommendation_id'],
  ProductClicked: ['recommendation_id'],
}

const INTERNAL_FIELDS = ['consent', 'bot'] as const

export interface BehaviorEvent {
  event_id: string
  business_id: string
  idempotency_key: string
  domain_owner: DomainOwner
  kind: 'behavior'
  type: BehaviorType
  version: 'v1'
  occurred_at: string
  producer: string
  aggregate_id: string
  aggregate_version: string
  payload: BehaviorPayload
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

function allowedPayloadFields(type: BehaviorType): readonly string[] {
  return [...BEHAVIOR_CATALOG[type], ...(OPTIONAL_FIELDS[type] ?? []), ...INTERNAL_FIELDS]
}

export function validateBehaviorEvent(event: BehaviorEvent): string[] {
  const errors: string[] = []
  for (const field of [
    'event_id', 'business_id', 'idempotency_key', 'domain_owner', 'kind', 'type',
    'version', 'occurred_at', 'producer', 'aggregate_id', 'aggregate_version',
  ] as const) {
    if (!event[field]) errors.push(`${field} is required`)
  }
  const allowed = BEHAVIOR_CATALOG[event.type]
  if (!allowed) {
    errors.push(`unknown behavior type: ${String(event.type)}`)
    return errors
  }
  if (event.kind !== 'behavior') errors.push('kind must be behavior')
  if (event.domain_owner !== DOMAIN_OWNER[event.type]) errors.push('domain_owner does not match type')
  if (event.version !== 'v1') errors.push('version must be v1')
  for (const field of allowed) {
    if (event.payload[field] === undefined || event.payload[field] === '') errors.push(`missing ${field}`)
  }
  if (event.payload.consent !== true) errors.push('consent must be true')
  const allowedFields = allowedPayloadFields(event.type)
  for (const field of Object.keys(event.payload)) {
    if (!allowedFields.includes(field)) errors.push(`forbidden field ${field}`)
  }
  return errors
}

export function createBehaviorEvent(
  type: BehaviorType,
  payload: BehaviorPayload,
  consent: boolean,
  now: () => Date = () => new Date(),
): BehaviorEvent {
  const eventId = newEventId(type.toLowerCase())
  const aggregateId = String(payload[PRIMARY_ID[type]] ?? eventId)
  return {
    event_id: eventId,
    business_id: aggregateId,
    idempotency_key: eventId,
    domain_owner: DOMAIN_OWNER[type],
    kind: 'behavior',
    type,
    version: 'v1',
    occurred_at: now().toISOString(),
    producer: 'customer-web',
    aggregate_id: aggregateId,
    aggregate_version: '1',
    payload: { ...payload, consent, bot: false },
  }
}

export function createTelemetry(options: TelemetryOptions) {
  const endpoint = options.endpoint ?? '/api/events'
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const now = options.now ?? (() => new Date())
  let consent = false
  let pending: BehaviorEvent[] = []
  let scheduled = false

  return {
    setConsent(value: boolean) {
      consent = value
      if (!value) pending = []
    },
    hasConsent(): boolean {
      return consent
    },
    track(type: BehaviorType, payload: BehaviorPayload): BehaviorEvent | null {
      if (!consent) return null
      const event = createBehaviorEvent(type, payload, true, now)
      if (validateBehaviorEvent(event).length) return null
      return event
    },
    record(type: BehaviorType, payload: BehaviorPayload): BehaviorEvent | null {
      const event = this.track(type, payload)
      if (!event) return null
      pending.push(event)
      if (!scheduled) {
        scheduled = true
        queueMicrotask(() => {
          scheduled = false
          void this.flush().catch(() => undefined)
        })
      }
      return event
    },
    async flush(): Promise<{ accepted: number; buffered: number; dropped: number }> {
      if (!pending.length) return { accepted: 0, buffered: 0, dropped: 0 }
      const batch = pending
      pending = []
      return this.send(batch)
    },
    async send(events: BehaviorEvent[]): Promise<{ accepted: number; buffered: number; dropped: number }> {
      const safe = events.filter(
        (event) => event.payload.consent === true && validateBehaviorEvent(event).length === 0,
      )
      if (!safe.length) return { accepted: 0, buffered: 0, dropped: 0 }
      const token = await options.getToken()
      if (!token) return { accepted: 0, buffered: 0, dropped: safe.length }
      const response = await fetchImpl(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
        body: JSON.stringify({ events: safe }),
      })
      if (!response.ok && response.status !== 202) {
        throw new Error(`behavior collector failed: ${response.status}`)
      }
      const body = (await response.json()) as {
        accepted?: number
        buffered?: number
        dropped?: number
      }
      return {
        accepted: body.accepted ?? 0,
        buffered: body.buffered ?? 0,
        dropped: body.dropped ?? 0,
      }
    },
  }
}

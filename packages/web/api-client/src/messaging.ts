import type { ApiClient } from './http'
import type { SocketTicketView } from './domains'

export interface RealtimeMessage {
  conversationId: number
  sequence: number
  sender: string
  body: string
}

export interface MessagingSocketOptions {
  WebSocketImpl?: typeof WebSocket
  location?: { protocol: string; host: string }
  onMessage?: (message: RealtimeMessage) => void
  onError?: (error: unknown) => void
}

export interface MessagingSocketHandle {
  close(): void
  ready: Promise<void>
}

/**
 * Opens the authenticated messaging socket using a one-time HTTP ticket.
 *
 * The server's durable history remains the authority; this socket only carries
 * committed messages. A reconnect or reload recovers from history.
 */
export function openMessagingSocket(
  client: ApiClient,
  options: MessagingSocketOptions = {},
): MessagingSocketHandle {
  const WebSocketImpl = options.WebSocketImpl ?? (typeof WebSocket !== 'undefined' ? WebSocket : undefined)
  if (!WebSocketImpl) {
    return { close: () => undefined, ready: Promise.resolve() }
  }
  let socket: WebSocket | null = null
  let closed = false
  const ready = client
    .post<SocketTicketView>('/api/messaging/socket-ticket', {})
    .then((ticket) => {
      if (closed) return
      if (!ticket || typeof ticket.ticket !== 'string' || !ticket.ticket) {
        options.onError?.(new Error('socket ticket response is missing a ticket'))
        return
      }
      const loc = options.location ?? globalThis.location
      if (!loc) return
      const scheme = loc.protocol === 'https:' ? 'wss' : 'ws'
      const url = `${scheme}://${loc.host}/api/messaging/socket?ticket=${encodeURIComponent(ticket.ticket)}`
      socket = new WebSocketImpl(url)
      socket.onmessage = (event) => {
        try {
          const payload = JSON.parse(String(event.data)) as Partial<RealtimeMessage>
          if (payload.conversationId === undefined || payload.sequence === undefined) return
          options.onMessage?.({
            conversationId: Number(payload.conversationId),
            sequence: Number(payload.sequence),
            sender: String(payload.sender ?? ''),
            body: String(payload.body ?? ''),
          })
        } catch (error) {
          options.onError?.(error)
        }
      }
      socket.onerror = (event) => options.onError?.(event)
    })
    .catch((error) => {
      options.onError?.(error)
    })
  return {
    close: () => {
      closed = true
      socket?.close()
      socket = null
    },
    ready,
  }
}

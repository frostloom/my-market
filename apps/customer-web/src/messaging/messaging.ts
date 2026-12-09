/**
 * Buyer/merchant conversations for the customer app.
 *
 * <p>MySQL is the authority: history is read from the durable store, not from
 * the socket. The socket only pushes a copy of a message the store already
 * committed, so a page that reloads still finds what was said, and a push that
 * never arrived is a missing notification rather than a missing message.
 *
 * <p>Participation is the permission. The server answers only the caller's own
 * conversations and refuses an id they are not in, so the page never sends a
 * buyer id and never decides who may read a thread.
 */
import { ApiClient } from '../shared/api'

export type ConversationStatus = 'DRAFT' | 'ACTIVE' | 'BLOCKED' | 'CLOSED' | 'PURGED'

export interface Conversation {
  conversationId: number
  contextKind: 'ORDER' | 'PRODUCT' | 'AFTER_SALE'
  contextRef: number
  shopId: number
  status: ConversationStatus
  participants: string[]
  blockedBy: string | null
  version: number
}

/** One stored message. `sequence` is the conversation's durable order. */
export interface Message {
  messageId: number
  conversationId: number
  sequence: number
  sender: string
  body: string
  attachmentRefs: string[]
}

/** The caller's conversations, newest first. Drafts included. */
export async function listConversations(client: ApiClient): Promise<Conversation[]> {
  return (await client.get<Conversation[]>('/api/conversations')) ?? []
}

/**
 * Drafts a conversation about an order, product or after-sale case.
 *
 * <p>The operation id is the command key: a retried create returns the draft it
 * already wrote. The context is checked against the order or product fact on
 * the server, never trusted from here.
 */
export async function createConversation(
  client: ApiClient,
  contextKind: Conversation['contextKind'],
  contextRef: number,
  shopId: number,
  operationId: string = crypto.randomUUID(),
): Promise<Conversation> {
  return client.post<Conversation>('/api/conversations', {
    contextKind,
    contextRef,
    shopId,
    operationId,
  })
}

/** Opens a draft, snapshotting the shop's current contacts as participants. */
export async function openConversation(
  client: ApiClient,
  conversationId: number,
  expectedVersion: number,
): Promise<Conversation> {
  return client.post<Conversation>(`/api/conversations/${conversationId}/open`, {
    expectedVersion,
  })
}

/**
 * Reads durable history after a sequence.
 *
 * <p>`after` is the last sequence the page already has; a fresh open asks from
 * zero. The limit is the server's to cap.
 */
export async function listMessages(
  client: ApiClient,
  conversationId: number,
  after = 0,
  limit = 50,
): Promise<Message[]> {
  const query = new URLSearchParams({ after: String(after), limit: String(limit) })
  return (
    (await client.get<Message[]>(
      `/api/conversations/${conversationId}/messages?${query.toString()}`,
    )) ?? []
  )
}

/**
 * Stores a message and pushes it to the participants.
 *
 * <p>The client message id is the deduplicator: a retried send returns the
 * stored message rather than writing a second one.
 */
export async function sendMessage(
  client: ApiClient,
  conversationId: number,
  body: string,
  clientMessageId: string = crypto.randomUUID(),
): Promise<Message> {
  return client.post<Message>(`/api/conversations/${conversationId}/messages`, {
    clientMessageId,
    body,
    attachmentRefs: [],
  })
}

/** Blocks the thread. New sends are refused; history stays readable. */
export async function blockConversation(
  client: ApiClient,
  conversationId: number,
  reason: string,
): Promise<Conversation> {
  return client.post<Conversation>(`/api/conversations/${conversationId}/block`, { reason })
}

/** Lifts the block. Only the participant who set it may. */
export async function unblockConversation(
  client: ApiClient,
  conversationId: number,
): Promise<Conversation> {
  return client.post<Conversation>(`/api/conversations/${conversationId}/unblock`)
}

/** Closes the thread. CLOSED is terminal. */
export async function closeConversation(
  client: ApiClient,
  conversationId: number,
): Promise<Conversation> {
  return client.post<Conversation>(`/api/conversations/${conversationId}/close`)
}

/** The labels the page shows. An unknown status is shown as its raw value. */
export const CONVERSATION_STATUS_LABELS: Record<string, string> = {
  DRAFT: '草稿',
  ACTIVE: '进行中',
  BLOCKED: '已屏蔽',
  CLOSED: '已关闭',
  PURGED: '已清除',
}

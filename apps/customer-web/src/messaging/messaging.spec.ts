import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import MessagingPage from './MessagingPage.vue'
import { ApiClient, ApiError } from '../shared/api'
import { createConversation, listMessages, sendMessage, type Conversation, type Message } from './messaging'

/**
 * The conversation page and the client that calls it.
 *
 * <p>What is pinned: a draft cannot send until it is opened, history comes from
 * the store rather than a socket, a send carries the client's message id, and a
 * refusal is shown rather than swallowed. An unreachable API is not "no chats".
 */

function stubFetch(body: unknown = [], status = 200) {
  const calls: { url: string; init?: RequestInit }[] = []
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return Promise.resolve(
      new Response(JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

const draft: Conversation = {
  conversationId: 7,
  contextKind: 'ORDER',
  contextRef: 42,
  shopId: 3,
  status: 'DRAFT',
  participants: ['buyer-1'],
  blockedBy: null,
  version: 1,
}

describe('the customer messaging client matches ConversationController', () => {
  it('drafts with POST /api/conversations and sends the command key', async () => {
    const calls = stubFetch({ conversationId: 7 }, 201)
    await createConversation(new ApiClient('http://api.test'), 'ORDER', 42, 3, 'op-1')
    expect(calls[0].url).toBe('http://api.test/api/conversations')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      contextKind: 'ORDER',
      contextRef: 42,
      shopId: 3,
      operationId: 'op-1',
    })
  })

  it('reads history from the store after a sequence', async () => {
    const calls = stubFetch([])
    await listMessages(new ApiClient('http://api.test'), 7, 5, 20)
    expect(calls[0].url).toBe('http://api.test/api/conversations/7/messages?after=5&limit=20')
  })

  it('sends with the client message id and an empty attachment list', async () => {
    const calls = stubFetch({ messageId: 1 }, 201)
    await sendMessage(new ApiClient('http://api.test'), 7, '在吗', 'm-1')
    expect(calls[0].url).toBe('http://api.test/api/conversations/7/messages')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      clientMessageId: 'm-1',
      body: '在吗',
      attachmentRefs: [],
    })
  })
})

describe('the messaging page', () => {
  class FakeApi extends ApiClient {
    rows: Conversation[] = [draft]
    messages: Message[] = []
    sent: { conversationId: number; body: string }[] = []
    opened = 0

    override async get<T>(path: string): Promise<T> {
      if (path === '/api/conversations') {
        return this.rows as unknown as T
      }
      if (path.startsWith('/api/conversations/')) {
        return this.messages as unknown as T
      }
      throw new Error(`unexpected GET ${path}`)
    }

    override async post<T>(path: string, body?: unknown): Promise<T> {
      if (path === '/api/conversations') {
        const created = { ...draft, conversationId: 8, contextRef: (body as { contextRef: number }).contextRef }
        this.rows = [created, ...this.rows]
        return created as unknown as T
      }
      const open = /^\/api\/conversations\/(\d+)\/open$/.exec(path)
      if (open) {
        this.opened++
        const updated = { ...this.rows.find((r) => r.conversationId === Number(open[1]))! }
        updated.status = 'ACTIVE'
        updated.version += 1
        this.rows = this.rows.map((r) => (r.conversationId === updated.conversationId ? updated : r))
        return updated as unknown as T
      }
      const send = /^\/api\/conversations\/(\d+)\/messages$/.exec(path)
      if (send) {
        this.sent.push({ conversationId: Number(send[1]), body: (body as { body: string }).body })
        return { messageId: 1, conversationId: Number(send[1]), sequence: 1, sender: 'buyer-1', body: (body as { body: string }).body, attachmentRefs: [] } as unknown as T
      }
      throw new Error(`unexpected POST ${path}`)
    }
  }

  it('shows a draft and offers to open it, not to send', async () => {
    const wrapper = mount(MessagingPage, { props: { api: new FakeApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="conversation-status"]').text()).toBe('草稿')
    await wrapper.find('[data-test="select-7"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="open"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="send"]').exists()).toBe(false)
  })

  it('opens a draft and then sends', async () => {
    const api = new FakeApi()
    const wrapper = mount(MessagingPage, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="select-7"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-test="open"]').trigger('click')
    await flushPromises()

    expect(api.opened).toBe(1)
    expect(wrapper.find('[data-test="send"]').exists()).toBe(true)

    await wrapper.find('[data-test="body"]').setValue('在吗')
    await wrapper.find('[data-test="send"]').trigger('click')
    await flushPromises()

    expect(api.sent).toEqual([{ conversationId: 7, body: '在吗' }])
  })

  it('refuses an empty message without calling the server', async () => {
    const api = new FakeApi()
    api.rows = [{ ...draft, status: 'ACTIVE' }]
    const wrapper = mount(MessagingPage, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="select-7"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-test="send"]').trigger('click')
    await flushPromises()

    expect(api.sent).toEqual([])
    expect(wrapper.find('[data-test="error"]').text()).toContain('消息不能为空')
  })

  it('does not claim there are no conversations before the read answers', async () => {
    class HangingApi extends FakeApi {
      override async get<T>(_path: string): Promise<T> {
        return new Promise<T>(() => {})
      }
    }
    const wrapper = mount(MessagingPage, { props: { api: new HangingApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="no-conversations"]').exists()).toBe(false)
  })
})

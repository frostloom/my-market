import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import MessagesPage from './MessagesPage.vue'
import { api, telemetry } from '../api'

vi.mock('../api', () => ({
  api: {
    conversations: vi.fn(),
    messages: vi.fn(),
    markConversationRead: vi.fn(),
    openConversation: vi.fn(),
    sendMessage: vi.fn(),
    blockConversation: vi.fn(),
    unblockConversation: vi.fn(),
    closeConversation: vi.fn(),
    createConversation: vi.fn(),
  },
  telemetry: { record: vi.fn() },
}))

async function mountPage() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/messages', component: MessagesPage },
      { path: '/reports', component: { template: '<div />' } },
    ],
  })
  await router.push('/messages')
  await router.isReady()
  return mount(MessagesPage, { global: { plugins: [router] } })
}

describe('customer messages page', () => {
  let conversation: Record<string, unknown>

  beforeEach(() => {
    vi.clearAllMocks()
    conversation = { conversationId: 4, shopId: 2, status: 'OPEN', blockedBy: null, version: 1 }
    vi.mocked(api.conversations).mockImplementation(async () => [conversation] as never)
    vi.mocked(api.messages).mockResolvedValue([
      { messageId: 8, sender: 'BUYER', body: '你好', sequence: 1, createdAt: '2026-12-01T00:00:00Z' },
    ] as never)
    vi.mocked(api.markConversationRead).mockResolvedValue(undefined as never)
    vi.mocked(api.blockConversation).mockImplementation(async () => {
      conversation = { ...conversation, status: 'BLOCKED', blockedBy: 'BUYER' }
      return conversation as never
    })
    vi.mocked(api.closeConversation).mockResolvedValue({ conversationId: 4, shopId: 2, status: 'CLOSED' } as never)
    vi.mocked(api.unblockConversation).mockResolvedValue({ conversationId: 4, shopId: 2, status: 'OPEN' } as never)
    vi.mocked(api.sendMessage).mockResolvedValue({ messageId: 9 } as never)
  })

  it('opens a conversation, marks it read, sends a message and links messages to reports', async () => {
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('#4'))!.trigger('click')
    await flushPromises()
    expect(api.markConversationRead).toHaveBeenCalledWith(4, 1)
    expect(wrapper.text()).toContain('你好')
    const reportLink = wrapper.find('a[href^="/reports"]')
    expect(reportLink.attributes('href')).toBe('/reports?targetType=MESSAGE&targetId=8&shopId=2&contentVersion=1')
    await wrapper.find('input[placeholder="输入消息"]').setValue('请问多久发货')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(api.sendMessage).toHaveBeenCalledWith(4, expect.objectContaining({ body: '请问多久发货' }))
    expect(telemetry.record).toHaveBeenCalledWith('ConversationOpened', expect.any(Object))
    wrapper.unmount()
  })

  it('refreshes the active conversation on the polling fallback', async () => {
    vi.useFakeTimers()
    try {
      const wrapper = await mountPage()
      await flushPromises()
      await wrapper.findAll('button').find((button) => button.text().includes('#4'))!.trigger('click')
      await flushPromises()

      vi.mocked(api.messages).mockResolvedValue([
        { messageId: 8, sender: 'BUYER', body: '你好', sequence: 1, createdAt: '2026-12-01T00:00:00Z' },
        { messageId: 9, sender: 'MERCHANT', body: '新回复', sequence: 2, createdAt: '2026-12-01T00:01:00Z' },
      ] as never)
      await vi.advanceTimersByTimeAsync(5000)
      await flushPromises()

      expect(wrapper.text()).toContain('新回复')
      expect(api.markConversationRead).toHaveBeenCalledWith(4, 2)
      wrapper.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it('requires a reason to block and disables sending after blocking', async () => {
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('#4'))!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text() === '屏蔽会话')!.trigger('click')
    await flushPromises()
    expect(api.blockConversation).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('请填写屏蔽原因')
    await wrapper.find('input[placeholder="填写后可屏蔽该会话"]').setValue('骚扰')
    await wrapper.findAll('button').find((button) => button.text() === '屏蔽会话')!.trigger('click')
    await flushPromises()
    expect(api.blockConversation).toHaveBeenCalledWith(4, '骚扰')
    expect(wrapper.find('input[placeholder="输入消息"]').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })
})

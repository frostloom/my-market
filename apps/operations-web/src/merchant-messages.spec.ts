import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import MerchantMessagesPage from './pages/MerchantMessagesPage.vue'
import { apiClient } from './api'

vi.mock('./api', () => ({
  apiClient: {
    get: vi.fn(),
    post: vi.fn(),
  },
}))

describe('merchant messages page', () => {
  let conversation: Record<string, unknown>

  beforeEach(() => {
    vi.clearAllMocks()
    conversation = { conversationId: 4, contextKind: 'PRODUCT', contextRef: 9, shopId: 2, status: 'OPEN', blockedBy: null, version: 1 }
    vi.mocked(apiClient.get).mockImplementation(async (path) => {
      if (path === '/api/conversations') {
        return [conversation] as never
      }
      return [{ messageId: 1, sender: 'BUYER', body: '有货吗', sequence: 1, createdAt: '2026-12-01T00:00:00Z' }] as never
    })
    vi.mocked(apiClient.post).mockImplementation(async (path) => {
      if (path.endsWith('/block')) {
        conversation = { ...conversation, status: 'BLOCKED', blockedBy: 'merchant' }
        return conversation as never
      }
      if (path.endsWith('/open')) {
        conversation = { ...conversation, status: 'OPEN', blockedBy: null, version: 2 }
        return conversation as never
      }
      return { ok: true } as never
    })
  })

  it('opens a conversation, loads messages, marks read and replies', async () => {
    const wrapper = mount(MerchantMessagesPage)
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('#4'))!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('有货吗')
    expect(apiClient.post).toHaveBeenCalledWith('/api/conversations/4/read', { sequence: 1 })
    await wrapper.find('input[placeholder="回复买家"]').setValue('现货可发')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(apiClient.post).toHaveBeenCalledWith(
      '/api/conversations/4/messages',
      expect.objectContaining({ body: '现货可发' }),
    )
    expect(wrapper.text()).toContain('回复已发送')
    wrapper.unmount()
  })

  it('refreshes the active conversation on the polling fallback', async () => {
    vi.useFakeTimers()
    try {
      const wrapper = mount(MerchantMessagesPage)
      await flushPromises()
      await wrapper.findAll('button').find((button) => button.text().includes('#4'))!.trigger('click')
      await flushPromises()

      const initialGet = vi.mocked(apiClient.get).getMockImplementation()!
      vi.mocked(apiClient.get).mockImplementation(async (path) => {
        if (path === '/api/conversations/4/messages') {
          return [
            { messageId: 1, sender: 'BUYER', body: '有货吗', sequence: 1, createdAt: '2026-12-01T00:00:00Z' },
            { messageId: 2, sender: 'BUYER', body: '新消息', sequence: 2, createdAt: '2026-12-01T00:01:00Z' },
          ] as never
        }
        return initialGet(path)
      })
      await vi.advanceTimersByTimeAsync(5000)
      await flushPromises()

      expect(wrapper.text()).toContain('新消息')
      expect(apiClient.post).toHaveBeenCalledWith('/api/conversations/4/read', { sequence: 2 })
      wrapper.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it('requires a block reason and disables sending once blocked', async () => {
    const wrapper = mount(MerchantMessagesPage)
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('#4'))!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text() === '屏蔽会话')!.trigger('click')
    await flushPromises()
    expect(apiClient.post).not.toHaveBeenCalledWith('/api/conversations/4/block', expect.anything())
    expect(wrapper.text()).toContain('请填写屏蔽原因')
    await wrapper.find('input[placeholder="填写后可屏蔽该会话"]').setValue('广告骚扰')
    await wrapper.findAll('button').find((button) => button.text() === '屏蔽会话')!.trigger('click')
    await flushPromises()
    expect(apiClient.post).toHaveBeenCalledWith('/api/conversations/4/block', { reason: '广告骚扰' })
    expect(wrapper.find('input[placeholder="回复买家"]').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })
})

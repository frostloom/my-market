import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AssistantPage from './AssistantPage.vue'
import { api, apiClient } from '../api'

vi.mock('../api', () => ({
  api: {
    workspaces: vi.fn(),
    tasks: vi.fn(),
    chat: vi.fn(),
    action: vi.fn(),
    workspaceAccess: vi.fn(),
  },
  apiClient: {
    streamSse: vi.fn(),
  },
}))

function chatResponse(overrides: Record<string, unknown> = {}) {
  return {
    session_id: 'session-1',
    reply: '好的',
    pending_confirm: false,
    pending_preview: '',
    pending_tool: '',
    pending_action: null,
    ...overrides,
  }
}

describe('assistant page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    vi.useRealTimers()
    vi.mocked(api.workspaces).mockResolvedValue([] as never)
    vi.mocked(api.tasks).mockResolvedValue({ tasks: [], pending_actions: [] } as never)
  })

  it('blocks messages when the selected workspace is not accessible', async () => {
    vi.mocked(api.workspaces).mockResolvedValue([{ workspace_id: 5, name: '团队空间' }] as never)
    vi.mocked(api.workspaceAccess).mockRejectedValue({ status: 403 } as never)
    const wrapper = mount(AssistantPage)
    await flushPromises()
    await wrapper.find('select').setValue(5)
    await wrapper.find('input[placeholder="发消息给 AI 客服"]').setValue('查询订单')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(api.workspaceAccess).toHaveBeenCalledWith(5)
    expect(apiClient.streamSse).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('无权访问该工作空间')
    wrapper.unmount()
  })

  it('shows expired confirmation notice, hides tool names, and re-previews the last message', async () => {
    vi.useFakeTimers()
    vi.mocked(api.workspaces).mockResolvedValue([] as never)
    vi.mocked(api.chat)
      .mockResolvedValueOnce(chatResponse({
        pending_confirm: true,
        pending_action: {
          action_id: 'a1',
          tool: 'add_to_cart',
          preview: '将商品加入购物车',
          status: 'pending_confirmation',
          expires_at: new Date(Date.now() - 1000).toISOString(),
        },
      }))
      .mockResolvedValueOnce(chatResponse({ reply: '已重新生成预览' }))
    const wrapper = mount(AssistantPage)
    await flushPromises()
    await wrapper.find('input[type="checkbox"]').setValue(false)
    await wrapper.find('input[placeholder="发消息给 AI 客服"]').setValue('把桌灯加入购物车')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain('待确认操作')
    expect(wrapper.text()).not.toContain('add_to_cart')
    vi.advanceTimersByTime(1000)
    await flushPromises()
    expect(wrapper.text()).toContain('本次确认已过期')
    const repreview = wrapper.findAll('button').find((button) => button.text() === '重新预览')
    await repreview!.trigger('click')
    await flushPromises()
    expect(api.chat).toHaveBeenCalledTimes(2)
    expect(vi.mocked(api.chat).mock.calls[1][0]).toMatchObject({
      session_id: 'session-1',
      message: '把桌灯加入购物车',
      stream: false,
    })
    wrapper.unmount()
    vi.useRealTimers()
  })

  it('requires a second confirmation modal before acknowledging an irreversible action', async () => {
    vi.mocked(api.chat).mockResolvedValue(chatResponse({
      pending_confirm: true,
      pending_action: {
        action_id: 'a2',
        tool: 'request_refund',
        display_name: '提交退款',
        preview: '为订单 #9 退款 ¥19.90',
        status: 'pending_confirmation',
        irreversible: true,
      },
    }))
    vi.mocked(api.action).mockResolvedValue(chatResponse({ reply: '退款已提交', pending_action: null }))
    const wrapper = mount(AssistantPage)
    await flushPromises()
    await wrapper.find('input[type="checkbox"]').setValue(false)
    await wrapper.find('input[placeholder="发消息给 AI 客服"]').setValue('申请退款')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    await wrapper.findAll('button').find((button) => button.text() === '确认')!.trigger('click')
    await flushPromises()
    expect(api.action).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').text()).toContain('提交退款')
    await wrapper.findAll('button').find((button) => button.text() === '我已知晓，确认执行')!.trigger('click')
    await flushPromises()
    expect(api.action).toHaveBeenCalledWith(
      expect.objectContaining({
        session_id: 'session-1',
        action_id: 'a2',
        decision: 'confirm',
        acknowledged_irreversible: true,
        confirmation_level: 2,
      }),
      undefined,
    )
    expect(wrapper.text()).toContain('退款已提交')
    wrapper.unmount()
  })

  it('surfaces SSE done errors instead of showing an empty reply', async () => {
    vi.mocked(apiClient.streamSse).mockImplementation(async (_path, _options, onEvent) => {
      onEvent({
        event: 'done',
        data: JSON.stringify(chatResponse({ reply: '', error: '会话不存在，请开启新对话' })),
      })
    })
    const wrapper = mount(AssistantPage)
    await flushPromises()
    await wrapper.find('input[placeholder="发消息给 AI 客服"]').setValue('你好')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').text()).toContain('会话不存在，请开启新对话')
    wrapper.unmount()
  })
})

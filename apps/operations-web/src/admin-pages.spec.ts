import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AdminModelsPage from './pages/AdminModelsPage.vue'
import AdminChannelsPage from './pages/AdminChannelsPage.vue'
import AdminCustomerServicePage from './pages/AdminCustomerServicePage.vue'
import AdminPlansPage from './pages/AdminPlansPage.vue'
import AdminVouchersPage from './pages/AdminVouchersPage.vue'
import AdminAssistantPage from './pages/AdminAssistantPage.vue'
import { api, apiClient } from './api'

vi.mock('./api', () => ({
  api: {
    adminGet: vi.fn(),
    adminPost: vi.fn(),
    adminDelete: vi.fn(),
    adminChat: vi.fn(),
  },
  apiClient: {
    streamSse: vi.fn(),
  },
}))

describe('structured AI admin pages', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('models page creates, toggles status and updates price', async () => {
    let models = [{
      id: 1,
      vendor: 'deepseek',
      model_id: 'deepseek-chat',
      name: 'Chat',
      input_price_cent: 100,
      output_price_cent: 200,
      context_len: 64000,
      tags: '["文本"]',
      status: 0,
    }]
    vi.mocked(api.adminGet).mockImplementation(async () => ({ items: models }) as never)
    vi.mocked(api.adminPost).mockImplementation(async (path, body) => {
      if (path === '/models/status') {
        models = models.map((model) => ({ ...model, status: Number((body as { status: number }).status) }))
      }
      return { ok: true } as never
    })
    const wrapper = mount(AdminModelsPage)
    await flushPromises()
    expect(wrapper.text()).toContain('文本')
    await wrapper.find('input[placeholder="deepseek"]').setValue('qwen')
    await wrapper.find('input[placeholder="deepseek-chat"]').setValue('qwen-max')
    await wrapper.findAll('button').find((button) => button.text() === '创建模型')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/models', expect.objectContaining({
      vendor: 'qwen',
      model_id: 'qwen-max',
      context_len: 4096,
      tags: [],
    }))
    await wrapper.findAll('button').find((button) => button.text() === '下架')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/models/status', { id: 1, status: 1 })
    await wrapper.find('input[aria-label="输入价"]').setValue(150)
    await wrapper.findAll('button').find((button) => button.text() === '改价')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/models/price', {
      id: 1,
      input_price_cent: 150,
      output_price_cent: 200,
    })
    wrapper.unmount()
  })

  it('channels page saves, discovers, imports and deletes channels', async () => {
    vi.mocked(api.adminGet).mockImplementation(async (path) => {
      if (path === '/channels') {
        return { items: [{ id: 1, name: '主渠道', base_url: 'https://api.example.com/v1', models: '["deepseek-chat"]', upstream_key: 'sk-***', weight: 1, status: 0 }] } as never
      }
      return [{ id: 1, name: '主渠道', breaker_state: 'closed', consecutive_fail: 2, next_closed_at: '2026-12-01T00:05:00Z' }] as never
    })
    vi.mocked(api.adminPost).mockImplementation(async (path) => {
      if (path === '/channels/discover') {
        return { models: [{ model_id: 'new-model', name: 'New Model', vendor: 'v', context_len: 1000, exists: false }] } as never
      }
      if (path === '/models/import') return { created: [{}], skipped: [] } as never
      return { ok: true } as never
    })
    const wrapper = mount(AdminChannelsPage)
    await flushPromises()
    await wrapper.find('input[placeholder="https://api.example.com/v1"]').setValue('https://up.example.com/v1')
    const inputs = wrapper.findAll('input')
    await inputs[0].setValue('新渠道')
    await inputs[2].setValue('deepseek-chat,*')
    await wrapper.findAll('button').find((button) => button.text() === '保存渠道')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/channels', expect.objectContaining({
      name: '新渠道',
      base_url: 'https://up.example.com/v1',
      models: '["deepseek-chat","*"]',
      upstream_key: '',
    }))
    await wrapper.findAll('button').find((button) => button.text() === '探测模型')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('closed')
    expect(wrapper.text()).toContain('2026-12-01T00:05:00Z')
    expect(api.adminPost).toHaveBeenCalledWith('/channels/discover', { provider_id: 1 })
    expect(wrapper.text()).toContain('new-model')
    await wrapper.findAll('button').find((button) => button.text() === '导入所选模型')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/models/import', expect.objectContaining({
      provider_id: 1,
      items: [expect.objectContaining({ model_id: 'new-model', input_price_cent: 0, output_price_cent: 0 })],
    }))
    expect(wrapper.text()).toContain('导入完成：新增 1，跳过 0')
    await wrapper.findAll('button').find((button) => button.text() === '删除')!.trigger('click')
    await flushPromises()
    expect(api.adminDelete).toHaveBeenCalledWith('/channels', { id: 1 })
    wrapper.unmount()
  })

  it('customer service page loads redacted state and saves with revision', async () => {
    vi.mocked(api.adminGet).mockResolvedValue({
      revision: 3,
      configured: true,
      encryption_ready: true,
      updated_at: '2026-12-01T00:00:00Z',
      llm: { base_url: 'https://llm.example/v1', model: 'chat', protocol: 'openai', max_output_tokens: 2048, api_key_configured: true },
      jev: { enabled: false, endpoint: '', model: '', api_key_configured: false },
    } as never)
    vi.mocked(api.adminPost).mockResolvedValue({
      revision: 4,
      configured: true,
      encryption_ready: true,
      updated_at: '2026-12-02T00:00:00Z',
      llm: { api_key_configured: true },
      jev: { api_key_configured: false },
    } as never)
    const wrapper = mount(AdminCustomerServicePage)
    await flushPromises()
    expect(wrapper.text()).toContain('配置版本：3')
    expect(wrapper.text()).toContain('已配置，留空沿用')
    const modelInput = wrapper.findAll('label.field').find((label) => label.text().startsWith('模型'))!.find('input')
    await modelInput.setValue('chat-v2')
    await wrapper.findAll('button').find((button) => button.text() === '保存并发布配置')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/customer-service', expect.objectContaining({
      revision: 3,
      llm: expect.objectContaining({ model: 'chat-v2', api_key: '' }),
      jev: expect.objectContaining({ enabled: false, api_key: '' }),
    }))
    expect(wrapper.text()).toContain('配置版本：4')
    wrapper.unmount()
  })

  it('plans page displays yuan price and edits with Go field names', async () => {
    vi.mocked(api.adminGet).mockResolvedValue({
      items: [{
        ID: 1, Name: '月卡', PlanType: 'recurring', PriceMoney: 29, ValidityDays: 30, RefreshHours: 5,
        WindowQuotaCent: 100, WeekQuotaCent: 200, CycleQuotaCent: 300, AllowedModels: '[]', TierQuota: '{}', Status: 0,
      }],
    } as never)
    vi.mocked(api.adminPost).mockResolvedValue({ ID: 1 } as never)
    const wrapper = mount(AdminPlansPage)
    await flushPromises()
    expect(wrapper.text()).toContain('¥29.00')
    await wrapper.findAll('button').find((button) => button.text() === '编辑')!.trigger('click')
    await wrapper.find('input').setValue('月卡升级')
    await wrapper.findAll('button').find((button) => button.text() === '保存修改')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/plans', expect.objectContaining({
      ID: 1,
      Name: '月卡升级',
      PriceMoney: 29,
      ValidityDays: 30,
    }))
    wrapper.unmount()
  })

  it('vouchers page shows issued codes once and table fields', async () => {
    vi.mocked(api.adminGet).mockResolvedValue({
      items: [{ id: 1, prefix: 'AGV-1234', amount_cent: 1000, expires_at: '2027-01-01T00:00:00Z', redeemed_at: null, created_at: '2026-12-01T00:00:00Z' }],
    } as never)
    vi.mocked(api.adminPost).mockResolvedValue({
      items: [{ code: 'AGV-FULL-CODE', item: { amount_cent: 1000, expires_at: '2027-01-01T00:00:00Z' } }],
    } as never)
    const wrapper = mount(AdminVouchersPage)
    await flushPromises()
    expect(wrapper.text()).toContain('AGV-1234')
    await wrapper.findAll('button').find((button) => button.text() === '生成兑换码')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/vouchers', { amount_money: 10, count: 1, validity_days: 30 })
    expect(wrapper.text()).toContain('AGV-FULL-CODE')
    wrapper.unmount()
  })

  it('admin assistant keeps trace and filtered telemetry and confirms irreversible actions', async () => {
    vi.mocked(api.adminChat).mockResolvedValue({
      session_id: 'admin-session',
      reply: '依据 [KB-1]，已准备退款',
      trace: [{ tool: 'search_platform_knowledge', phase: 'execute', outcome: 'success', confirmed: false, duration_ms: 12, result: 'ok' }],
      telemetry: { total_latency_ms: 25, runtime: { internal_path: '/srv/agent' } },
      pending_confirm: true,
      pending_preview: '',
      pending_tool: '',
      pending_action: {
        action_id: 'act-1',
        tool: 'request_refund',
        display_name: '提交退款',
        preview: '退款 ¥19.90',
        status: 'pending_confirmation',
        irreversible: true,
      },
    } as never)
    vi.mocked(api.adminPost).mockResolvedValue({
      session_id: 'admin-session',
      reply: '已提交',
      pending_confirm: false,
      pending_preview: '',
      pending_tool: '',
      pending_action: null,
    } as never)
    const wrapper = mount(AdminAssistantPage)
    await flushPromises()
    await wrapper.find('input[type="checkbox"]').setValue(false)
    await wrapper.find('input[placeholder="输入管理端消息"]').setValue('查看退款')
    await wrapper.find('form.composer').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain('依据 [KB-1]')
    await wrapper.findAll('button').find((button) => button.text() === '查看调用过程与遥测')!.trigger('click')
    expect(wrapper.text()).toContain('search_platform_knowledge')
    expect(wrapper.text()).toContain('"total_latency_ms": 25')
    expect(wrapper.text()).not.toContain('/srv/agent')
    await wrapper.findAll('button').find((button) => button.text() === '确认')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').text()).toContain('二次确认')
    await wrapper.findAll('button').find((button) => button.text() === '我已知晓，确认执行')!.trigger('click')
    await flushPromises()
    expect(api.adminPost).toHaveBeenCalledWith('/actions', expect.objectContaining({
      session_id: 'admin-session',
      action_id: 'act-1',
      decision: 'confirm',
      acknowledged_irreversible: true,
      confirmation_level: 2,
    }))
    wrapper.unmount()
  })
})

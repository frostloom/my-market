import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import WorkspacePage from './WorkspacePage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: {
    workspaces: vi.fn(),
    models: vi.fn(),
    plans: vi.fn(),
    createWorkspace: vi.fn(),
    workspaceAccess: vi.fn(),
    workspaceOverview: vi.fn(),
    workspaceMembers: vi.fn(),
    workspaceKeys: vi.fn(),
    workspaceUsage: vi.fn(),
    history: vi.fn(),
    messagesHistory: vi.fn(),
    addWorkspaceMember: vi.fn(),
    updateWorkspaceMember: vi.fn(),
    removeWorkspaceMember: vi.fn(),
    createWorkspaceKey: vi.fn(),
    revokeWorkspaceKey: vi.fn(),
    setWorkspaceKeyStatus: vi.fn(),
    redeemWorkspaceVoucher: vi.fn(),
    cancelWorkspaceSubscription: vi.fn(),
    catalog: vi.fn(),
    addToCart: vi.fn(),
  },
}))

async function mountPage() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/workspace', component: WorkspacePage },
      { path: '/assistant', component: { template: '<div />' } },
      { path: '/checkout', component: { template: '<div />' } },
    ],
  })
  await router.push('/workspace')
  await router.isReady()
  return mount(WorkspacePage, { global: { plugins: [router] } })
}

describe('workspace page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(api.workspaces).mockResolvedValue([{ workspace_id: 5, name: '团队空间', kind: 'ORGANIZATION', role: 'OWNER' }] as never)
    vi.mocked(api.models).mockResolvedValue([{ id: 1, name: 'DeepSeek Chat' }] as never)
    vi.mocked(api.plans).mockResolvedValue([{ ID: 1, Name: '月卡', PriceMoney: 29 }] as never)
    vi.mocked(api.workspaceAccess).mockResolvedValue({
      workspace_id: 5,
      role: 'OWNER',
      can_use_ai: true,
      can_view_billing: true,
      can_manage_members: true,
      can_manage_keys: true,
      can_view_usage: true,
    } as never)
    vi.mocked(api.workspaceOverview).mockResolvedValue({ overview: { balance_cent: 1200 } } as never)
    vi.mocked(api.workspaceMembers).mockResolvedValue([
      { subject_id: 'alice', role: 'OWNER', status: 0, created_at: '2026-12-01T00:00:00Z' },
    ] as never)
    vi.mocked(api.workspaceKeys).mockResolvedValue([
      { id: 1, name: 'prod', key_prefix: 'sk-12', status: 0, created_at: '2026-12-01T00:00:00Z' },
    ] as never)
    vi.mocked(api.workspaceUsage).mockResolvedValue({
      by_actor: [{ actor_subject_id: 'alice', calls: 4, input_tokens: 100, output_tokens: 20, cost_cent: 30 }],
      by_key: [{ api_key_id: 1, name: 'prod', calls: 2, input_tokens: 50, output_tokens: 10, cost_cent: 15 }],
    } as never)
    vi.mocked(api.history).mockResolvedValue({
      items: [{ id: 9, session_id: 's1', tool: 'search_products', outcome: 'success', result: '找到 2 件', created_at: '2026-12-01T00:00:00Z' }],
      has_more: false,
    } as never)
    vi.mocked(api.messagesHistory).mockResolvedValue({
      items: [{ id: 8, session_id: 's1', role: 'assistant', content: '推荐桌灯', created_at: '2026-12-01T00:00:00Z' }],
      has_more: false,
    } as never)
    vi.mocked(api.createWorkspaceKey).mockResolvedValue({ key: 'sk-secret-once', item: { id: 2 } } as never)
    vi.mocked(api.catalog).mockResolvedValue([] as never)
    vi.mocked(api.redeemWorkspaceVoucher).mockResolvedValue({ amount_cent: 1000, balance_cent: 2200, already_redeemed: false } as never)
    vi.mocked(api.cancelWorkspaceSubscription).mockResolvedValue({ plan_name: '月卡', refund: 0, current_cycle_end: '2027-01-01T00:00:00Z' } as never)
  })

  it('shows workspace capabilities, usage, history and plan catalog with Go plan fields', async () => {
    const wrapper = await mountPage()
    await flushPromises()
    expect(wrapper.text()).toContain('DeepSeek Chat')
    expect(wrapper.text()).toContain('月卡 · ¥29.00')
    await wrapper.findAll('button').find((button) => button.text().includes('团队空间'))!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('alice')
    expect(wrapper.text()).toContain('prod')
    expect(wrapper.text()).toContain('search_products')
    expect(wrapper.text()).toContain('推荐桌灯')
    expect(wrapper.text()).toContain('¥0.30')
    expect(wrapper.text()).not.toContain('更新时间')
    wrapper.unmount()
  })

  it('keeps the newly created API key visible after reloading workspace details', async () => {
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('团队空间'))!.trigger('click')
    await flushPromises()
    await wrapper.find('input[placeholder="Key 名称"]').setValue('ci')
    await wrapper.findAll('button').find((button) => button.text() === '创建 API Key')!.trigger('click')
    await flushPromises()
    expect(api.createWorkspaceKey).toHaveBeenCalledWith(5, { name: 'ci' })
    expect(wrapper.text()).toContain('sk-secret-once')
    wrapper.unmount()
  })

  it('redeems a voucher and cancels the active subscription for the selected workspace', async () => {
    vi.mocked(api.workspaceOverview).mockResolvedValue({
      overview: {
        balance_cent: 1200,
        subscription: { PlanID: 1, Status: 'active', AutoRenew: true, CycleEnd: '2027-01-01T00:00:00Z' },
      },
    } as never)
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('团队空间'))!.trigger('click')
    await flushPromises()
    await wrapper.find('input[placeholder="输入余额兑换码 AGV-..."]').setValue('AGV-TEST')
    await wrapper.findAll('button').find((button) => button.text() === '兑换余额')!.trigger('click')
    await flushPromises()
    expect(api.redeemWorkspaceVoucher).toHaveBeenCalledWith(5, 'AGV-TEST')
    await wrapper.findAll('button').find((button) => button.text() === '取消订阅续费')!.trigger('click')
    await flushPromises()
    expect(api.cancelWorkspaceSubscription).toHaveBeenCalledWith(5)
    wrapper.unmount()
  })

  it('adds an entitlement product to the cart and opens checkout for the selected workspace', async () => {
    vi.mocked(api.catalog).mockResolvedValue([
      { productId: 31, name: 'AI 余额 100 元', entitlementKind: 'CREDIT', priceCents: 9900 },
    ] as never)
    vi.mocked(api.addToCart).mockResolvedValue({} as never)
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('团队空间'))!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text() === '购买并结算')!.trigger('click')
    await flushPromises()
    expect(api.addToCart).toHaveBeenCalledWith(expect.objectContaining({ productId: 31, quantity: 1 }))
    wrapper.unmount()
  })

  it('disables management actions and skips history for a read-only billing member', async () => {
    vi.mocked(api.workspaceAccess).mockResolvedValue({
      workspace_id: 5,
      role: 'BILLING_VIEWER',
      can_use_ai: false,
      can_view_billing: true,
      can_manage_members: false,
      can_manage_keys: false,
      can_view_usage: true,
    } as never)
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('团队空间'))!.trigger('click')
    await flushPromises()
    expect(api.history).not.toHaveBeenCalled()
    const createKey = wrapper.findAll('button').find((button) => button.text() === '创建 API Key')!
    expect(createKey.attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('AI 对话：不可用')
    wrapper.unmount()
  })
})

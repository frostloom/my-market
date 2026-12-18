import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AdminInterventionPage from './pages/AdminInterventionPage.vue'
import OpsColumnsPage from './pages/OpsColumnsPage.vue'

const adminPost: ReturnType<typeof vi.fn> = vi.fn(async () => ({ action_id: 'act_1', state: 'cancelled' }))
const adminGet: ReturnType<typeof vi.fn> = vi.fn(async () => ({
  items: [{ event_type: 'action.admin_terminated', action_id: 'act_1' }],
}))
const contentAdminColumns: ReturnType<typeof vi.fn> = vi.fn(async () => [
  {
    columnId: 1,
    name: '首页精选',
    slug: 'home-featured',
    description: '每日推荐',
    position: 1,
    status: 'DRAFT',
    version: 1,
    productIds: [10],
  },
])
const createContentColumn: ReturnType<typeof vi.fn> = vi.fn(async () => ({ columnId: 2 }))

vi.mock('./api', () => ({
  api: {
    adminPost: (...args: unknown[]) => adminPost(...args),
    adminGet: (...args: unknown[]) => adminGet(...args),
    contentAdminColumns: () => contentAdminColumns(),
    createContentColumn: (...args: unknown[]) => createContentColumn(...args),
    updateContentColumn: vi.fn(async () => ({})),
    changeContentColumnStatus: vi.fn(async () => ({})),
    assignContentProduct: vi.fn(async () => ({})),
    removeContentProduct: vi.fn(async () => ({})),
  },
}))

describe('operations backlog pages', () => {
  it('submits admin intervention and loads action events', async () => {
    const wrapper = mount(AdminInterventionPage)
    await wrapper.find('input').setValue('sid-1')
    await wrapper.findAll('input')[1].setValue('act_1')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(adminPost).toHaveBeenCalledWith('/actions', expect.objectContaining({
      session_id: 'sid-1', action_id: 'act_1', decision: 'terminate', tenant_id: 1,
    }))
    expect(adminGet).toHaveBeenCalledWith('/agent-events', { action_id: 'act_1' })
    expect(wrapper.text()).toContain('action.admin_terminated')
  })

  it('lists columns and creates a new column', async () => {
    const wrapper = mount(OpsColumnsPage)
    await flushPromises()
    expect(wrapper.text()).toContain('首页精选')
    expect(wrapper.text()).toContain('#10')
  })
})

import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AdminKnowledgePage from './pages/AdminKnowledgePage.vue'

const adminGet: ReturnType<typeof vi.fn> = vi.fn(async () => ({
  items: [{
    id: 'KB-001',
    title: '退款到账时效',
    version: '1.0.0',
    status: 'approved',
    reviewed_at: '2026-12-18',
    scope: '售后退款',
    aliases: ['退款多久到账'],
    sources: [{ path: 'ops/knowledge/refund', symbol: 'manual' }],
    paragraphs: ['退款审核通过后 1-3 个工作日到账。'],
    updated_by: 'ops-1',
  }],
}))
const adminPost: ReturnType<typeof vi.fn> = vi.fn(async () => ({ id: 'KB-002' }))
const adminDelete: ReturnType<typeof vi.fn> = vi.fn(async () => ({ deleted: 'KB-001' }))

vi.mock('./api', () => ({
  api: {
    adminGet: (...args: unknown[]) => adminGet(...args),
    adminPost: (...args: unknown[]) => adminPost(...args),
    adminDelete: (...args: unknown[]) => adminDelete(...args),
  },
}))

describe('runtime knowledge page', () => {
  it('lists runtime documents and deletes one', async () => {
    const wrapper = mount(AdminKnowledgePage)
    await flushPromises()
    expect(wrapper.text()).toContain('退款到账时效')
    const deleteButton = wrapper.findAll('button').find((button) => button.text() === '删除')
    expect(deleteButton).toBeTruthy()
    await deleteButton!.trigger('click')
    await flushPromises()
    expect(adminDelete).toHaveBeenCalledWith('/knowledge/KB-001')
    expect(wrapper.text()).toContain('已删除 KB-001')
  })
})

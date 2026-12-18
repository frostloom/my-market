import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AdminResourcePage from './pages/AdminResourcePage.vue'

vi.mock('./api', () => ({
  api: {
    adminGet: vi.fn(async () => ({ ok: true, tenants: 3 })),
    adminPost: vi.fn(async () => ({ saved: true })),
  },
}))

describe('operations admin resource page', () => {
  it('loads data and submits JSON', async () => {
    const wrapper = mount(AdminResourcePage, { props: { title: '网关总览', endpoint: '/overview', postPath: '/overview' } })
    await flushPromises()
    expect(wrapper.text()).toContain('"tenants": 3')
    await wrapper.find('textarea').setValue('{"mode":"test"}')
    await wrapper.find('section.panel button.btn').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('已提交')
  })
})

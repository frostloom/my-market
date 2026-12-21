import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import ReportsPage from './ReportsPage.vue'
import { api } from '../api'

vi.mock('../api', () => ({
  api: {
    reports: vi.fn(),
    submitReport: vi.fn(),
    reportTimeline: vi.fn(),
    appealReport: vi.fn(),
  },
}))

async function mountPage(path: string) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/reports', component: ReportsPage },
      { path: '/messages', component: { template: '<div />' } },
    ],
  })
  await router.push(path)
  await router.isReady()
  return { router, wrapper: mount(ReportsPage, { global: { plugins: [router] } }) }
}

describe('reports page', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(api.reports).mockResolvedValue([
      {
        reportId: 1,
        targetType: 'REVIEW',
        targetId: 2,
        shopId: 3,
        reason: '不实评价',
        evidenceRef: 'review:2:v1',
        status: 'rejected',
      },
    ] as never)
    vi.mocked(api.reportTimeline).mockResolvedValue([
      { actor: 'ops', action: 'report.reject', detail: '证据不足' },
    ] as never)
    vi.mocked(api.submitReport).mockResolvedValue({ reportId: 2 } as never)
    vi.mocked(api.appealReport).mockResolvedValue({ reportId: 1, status: 'appealed' } as never)
  })

  it('prefills report context from the route and submits operation id', async () => {
    const { wrapper } = await mountPage('/reports?targetType=MESSAGE&targetId=9&shopId=3&contentVersion=1')
    await flushPromises()
    expect(wrapper.find('select').element.value).toBe('MESSAGE')
    await wrapper.find('input[placeholder="请描述问题"]').setValue('辱骂内容')
    await wrapper.findAll('button').find((button) => button.text() === '提交举报')!.trigger('click')
    await flushPromises()
    expect(api.submitReport).toHaveBeenCalledWith(expect.objectContaining({
      targetType: 'MESSAGE',
      targetId: 9,
      shopId: 3,
      contentVersion: 1,
      reason: '辱骂内容',
    }))
    expect(String(vi.mocked(api.submitReport).mock.calls[0][0].operationId)).toMatch(/^report-/)
    wrapper.unmount()
  })

  it('loads the timeline and submits an appeal for a rejected report', async () => {
    const { wrapper } = await mountPage('/reports')
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text() === '查看处理进度')!.trigger('click')
    await flushPromises()
    expect(api.reportTimeline).toHaveBeenCalledWith(1)
    expect(wrapper.text()).toContain('证据不足')
    await wrapper.find('input[placeholder="填写申诉理由"]').setValue('补充了截图')
    await wrapper.findAll('button').find((button) => button.text() === '提交申诉')!.trigger('click')
    await flushPromises()
    expect(api.appealReport).toHaveBeenCalledWith(1, { detail: '补充了截图' })
    wrapper.unmount()
  })
})

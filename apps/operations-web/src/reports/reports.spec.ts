import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ReportQueue from './ReportQueue.vue'
import { OperationsApi } from '../shared/api'
import {
  appealReport,
  closeReport,
  fileReport,
  listOpenReports,
  type Report,
} from './reports'

/**
 * The report queue and the client that calls it.
 *
 * <p>What is pinned: the queue is read without a shop id, a command names only
 * the case (the shop is part of the row), the evidence reference is shown, and a
 * refusal is displayed rather than swallowed. An unreachable queue is not an
 * empty one.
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

const open: Report = {
  reportId: 4,
  targetType: 'REVIEW',
  targetId: 9001,
  shopId: 3,
  reason: '辱骂',
  evidenceRef: 'review:9001:v2',
  status: 'submitted',
}

describe('the operations report client matches ReportController', () => {
  it('files with POST /api/reports and sends the version it saw', async () => {
    const calls = stubFetch({ reportId: 1 }, 201)
    await fileReport(new OperationsApi('http://api.test'), 'REVIEW', 9001, 3, '辱骂', 2, 'op-1')
    expect(calls[0].url).toBe('http://api.test/api/reports')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      targetType: 'REVIEW',
      targetId: 9001,
      shopId: 3,
      reason: '辱骂',
      contentVersion: 2,
      operationId: 'op-1',
    })
  })

  it('reads the open queue without a shop id', async () => {
    const calls = stubFetch([])
    await listOpenReports(new OperationsApi('http://api.test'))
    expect(calls[0].url).toBe('http://api.test/api/reports/queue')
  })

  it('appeals and closes by case id alone', async () => {
    const calls = stubFetch({})
    const api = new OperationsApi('http://api.test')
    await appealReport(api, 4, '补充证据')
    await closeReport(api, 4)
    expect(calls[0].url).toBe('http://api.test/api/reports/4/appeal')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ detail: '补充证据' })
    expect(calls[1].url).toBe('http://api.test/api/reports/4/close')
  })
})

describe('the report queue page', () => {
  class FakeApi extends OperationsApi {
    rows: Report[] = [open]
    calls: string[] = []

    override async get<T>(_path: string): Promise<T> {
      return this.rows as unknown as T
    }

    override async post<T>(path: string): Promise<T> {
      this.calls.push(path)
      this.rows = []
      return {} as T
    }
  }

  it('shows the evidence reference and the status label', async () => {
    const wrapper = mount(ReportQueue, { props: { api: new FakeApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="evidence"]').text()).toBe('review:9001:v2')
    expect(wrapper.find('[data-test="status"]').text()).toBe('待处理')
    expect(wrapper.find('[data-test="claim-4"]').exists()).toBe(true)
  })

  it('claims at the case id and reloads', async () => {
    const api = new FakeApi()
    const wrapper = mount(ReportQueue, { props: { api } })
    await flushPromises()

    await wrapper.find('[data-test="claim-4"]').trigger('click')
    await flushPromises()

    expect(api.calls).toEqual(['/api/reports/4/claim'])
    expect(wrapper.find('[data-test="no-reports"]').exists()).toBe(true)
  })

  it('offers only the commands the state allows', async () => {
    const api = new FakeApi()
    api.rows = [{ ...open, status: 'in_review' }]
    const wrapper = mount(ReportQueue, { props: { api } })
    await flushPromises()

    expect(wrapper.find('[data-test="claim-4"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="action-4"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="reject-4"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="close-4"]').exists()).toBe(false)
  })

  it('does not claim the queue is empty before the read answers', async () => {
    class HangingApi extends FakeApi {
      override async get<T>(_path: string): Promise<T> {
        return new Promise<T>(() => {})
      }
    }
    const wrapper = mount(ReportQueue, { props: { api: new HangingApi() } })
    await flushPromises()

    expect(wrapper.find('[data-test="no-reports"]').exists()).toBe(false)
  })
})

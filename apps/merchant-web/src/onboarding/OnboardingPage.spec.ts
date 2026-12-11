import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OnboardingPage from './OnboardingPage.vue'
import { ApiError, MerchantApi, type MerchantApplication } from '../shared/api'

/**
 * The merchant's own onboarding screen.
 *
 * <p>What is pinned: a merchant who never applied is shown the form; a merchant
 * whose application is waiting is told so and offered no form (a second
 * application is a 409); a rejected application is explained and the form is
 * offered again. Before this screen the console could only say "you have no
 * shops", which reads identically in all three states.
 */
class FakeApi extends MerchantApi {
  application: MerchantApplication | null = null
  submitted: { shopName: string; contactPhone: string }[] = []
  failApply: ApiError | null = null

  override async myApplication(): Promise<MerchantApplication | null> {
    return this.application
  }

  override async applyAsMerchant(shopName: string, contactPhone: string): Promise<number> {
    if (this.failApply) {
      throw this.failApply
    }
    this.submitted.push({ shopName, contactPhone })
    this.application = {
      applicationId: 9,
      shopName,
      contactPhone,
      status: 'PENDING',
      version: 1,
    }
    return 9
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(OnboardingPage, { props: { api } })
  await flushPromises()
  return { wrapper, api }
}

async function fillAndSubmit(wrapper: Awaited<ReturnType<typeof mounted>>['wrapper']) {
  await wrapper.find('[data-test="application-shop"]').setValue('林记百货')
  await wrapper.find('[data-test="application-phone"]').setValue('13800000000')
  await wrapper.find('[data-test="submit-application"]').trigger('click')
  await flushPromises()
}

describe('merchant onboarding page', () => {
  it('offers the form to a merchant who never applied', async () => {
    const { wrapper } = await mounted()
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="application-status"]').exists()).toBe(false)
  })

  it('submits the application and shows it as waiting', async () => {
    const { wrapper, api } = await mounted()

    await fillAndSubmit(wrapper)

    expect(api.submitted).toEqual([{ shopName: '林记百货', contactPhone: '13800000000' }])
    expect(wrapper.find('[data-test="application-status"]').text()).toContain('审核中')
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(false)
  })

  it('tells a merchant with a waiting application and offers no second form', async () => {
    const api = new FakeApi()
    api.application = {
      applicationId: 9,
      shopName: '林记百货',
      contactPhone: '13800000000',
      status: 'PENDING',
      version: 1,
    }

    const { wrapper } = await mounted(api)

    expect(wrapper.find('[data-test="application-status"]').text()).toContain('审核中')
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(false)
  })

  it('explains a rejection and lets the merchant apply again', async () => {
    const api = new FakeApi()
    api.application = {
      applicationId: 9,
      shopName: '林记百货',
      contactPhone: '13800000000',
      status: 'REJECTED',
      version: 2,
    }

    const { wrapper } = await mounted(api)

    expect(wrapper.find('[data-test="application-status"]').text()).toContain('未通过')
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(true)
  })

  it('shows the server refusal rather than a success', async () => {
    const api = new FakeApi()
    api.failApply = new ApiError(409, 'subject-1 already has pending application 4')

    const { wrapper } = await mounted(api)
    await fillAndSubmit(wrapper)

    expect(wrapper.find('[data-test="error"]').text()).toContain('already has pending application')
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(true)
  })

  it('does not submit a blank shop name', async () => {
    const { wrapper, api } = await mounted()

    await wrapper.find('[data-test="submit-application"]').trigger('click')
    await flushPromises()

    expect(api.submitted).toEqual([])
    expect(wrapper.find('[data-test="error"]').exists()).toBe(true)
  })

  it('re-reads and tells the shell to look again when the status is refreshed', async () => {
    const api = new FakeApi()
    api.application = {
      applicationId: 9,
      shopName: '林记百货',
      contactPhone: '13800000000',
      status: 'PENDING',
      version: 1,
    }
    const { wrapper } = await mounted(api)

    // The platform approved it while the merchant sat on this screen.
    api.application = { ...api.application, status: 'APPROVED', version: 2 }
    await wrapper.find('[data-test="refresh-application"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="application-status"]').text()).toContain('已通过')
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })

  /**
   * An approved application with no visible shop is a stale shop read, not a
   * reason to apply again. The form must stay hidden and the page must say
   * what is actually true.
   */
  it('does not offer a new application to a merchant whose application was approved', async () => {
    const api = new FakeApi()
    api.application = {
      applicationId: 9,
      shopName: '林记百货',
      contactPhone: '13800000000',
      status: 'APPROVED',
      version: 2,
    }

    const { wrapper } = await mounted(api)

    expect(wrapper.find('[data-test="status-approved"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="application-form"]').exists()).toBe(false)
  })
})

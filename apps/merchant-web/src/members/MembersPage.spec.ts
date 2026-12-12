import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import MembersPage from './MembersPage.vue'
import { ApiError, MerchantApi, type ShopMember } from '../shared/api'

class FakeApi extends MerchantApi {
  members: ShopMember[] = [
    { subjectId: 'owner-1', role: 'OWNER' },
    { subjectId: 'staff-1', role: 'STAFF' },
  ]
  granted: { shopId: number; subjectId: string }[] = []
  revoked: { shopId: number; subjectId: string }[] = []
  failGrant: ApiError | null = null

  override async listShopMembers(shopId: number): Promise<ShopMember[]> {
    return shopId === 7 ? this.members : []
  }

  override async grantShopMember(shopId: number, subjectId: string): Promise<ShopMember> {
    if (this.failGrant) {
      throw this.failGrant
    }
    this.granted.push({ shopId, subjectId })
    const member = { subjectId, role: 'STAFF' as const }
    this.members = [...this.members, member]
    return member
  }

  override async revokeShopMember(shopId: number, subjectId: string): Promise<void> {
    this.revoked.push({ shopId, subjectId })
    this.members = this.members.filter((member) => member.subjectId !== subjectId)
  }
}

async function mounted(api = new FakeApi()) {
  const wrapper = mount(MembersPage, { props: { api, shopId: 7 } })
  await flushPromises()
  return { wrapper, api }
}

describe('merchant members page', () => {
  it('shows the owner and staff roster', async () => {
    const { wrapper } = await mounted()

    expect(wrapper.find('[data-test="member-owner-1"]').text()).toContain('OWNER')
    expect(wrapper.find('[data-test="member-staff-1"]').text()).toContain('STAFF')
  })

  it('adds a staff member and re-reads the roster', async () => {
    const { wrapper, api } = await mounted()

    await wrapper.find('[data-test="member-subject"]').setValue('staff-2')
    await wrapper.find('[data-test="add-member"]').trigger('click')
    await flushPromises()

    expect(api.granted).toEqual([{ shopId: 7, subjectId: 'staff-2' }])
    expect(wrapper.find('[data-test="member-staff-2"]').exists()).toBe(true)
  })

  it('does not call the server for a blank subject', async () => {
    const { wrapper, api } = await mounted()

    await wrapper.find('[data-test="add-member"]').trigger('click')
    await flushPromises()

    expect(api.granted).toEqual([])
    expect(wrapper.find('[data-test="error"]').text()).toContain('成员')
  })

  it('asks before removing a member', async () => {
    const { wrapper, api } = await mounted()

    await wrapper.find('[data-test="remove-staff-1"]').trigger('click')
    expect(api.revoked).toEqual([])

    await wrapper.find('[data-test="confirm-remove-staff-1"]').trigger('click')
    await flushPromises()

    expect(api.revoked).toEqual([{ shopId: 7, subjectId: 'staff-1' }])
    expect(wrapper.find('[data-test="member-staff-1"]').exists()).toBe(false)
  })

  it('does not offer removal for the owner', async () => {
    const { wrapper } = await mounted()

    expect(wrapper.find('[data-test="remove-owner-1"]').exists()).toBe(false)
  })

  it('shows a server refusal rather than pretending the grant worked', async () => {
    const api = new FakeApi()
    api.failGrant = new ApiError(409, 'shop member already exists: staff-1')
    const { wrapper } = await mounted(api)

    await wrapper.find('[data-test="member-subject"]').setValue('staff-1')
    await wrapper.find('[data-test="add-member"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="error"]').text()).toContain('already exists')
  })
})

import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpsProductsPage from './pages/OpsProductsPage.vue'
import { api } from './api'

vi.mock('./api', () => ({
  api: {
    pendingProducts: vi.fn(async () => []),
    productOperations: vi.fn(async () => ({
      categories: [
        { category: '家居', total: 2, published: 1, pendingReview: 1, draft: 0, delisted: 0 },
        { category: '数码', total: 1, published: 0, pendingReview: 0, draft: 1, delisted: 0 },
      ],
      products: [
        {
          productId: 10,
          shopId: 7,
          name: '蘑菇桌灯',
          spec: '燕麦白',
          category: '家居',
          aiProduct: false,
          entitlementKind: 'NONE',
          priceCents: 19900,
          status: 'PUBLISHED',
          version: 3,
          priceVersion: 1,
        },
      ],
      total: 1,
    })),
    createProduct: vi.fn(async () => ({ productId: 11, version: 1 })),
    reviewProduct: vi.fn(async () => ({})),
  },
}))

describe('operations category view', () => {
  it('renders category totals and filters by the selected category', async () => {
    const wrapper = mount(OpsProductsPage)
    await flushPromises()
    expect(wrapper.text()).toContain('多品类运营视图')
    expect(wrapper.text()).toContain('家居 · 2')
    expect(wrapper.text()).toContain('蘑菇桌灯')

    const categoryButton = wrapper.findAll('button').find((button) => button.text().includes('家居 · 2'))
    await categoryButton!.trigger('click')
    await flushPromises()
    expect(vi.mocked(api.productOperations)).toHaveBeenLastCalledWith(expect.objectContaining({
      category: '家居',
    }))
  })

  it('creates an on-behalf draft with its category', async () => {
    const wrapper = mount(OpsProductsPage)
    await flushPromises()
    const section = wrapper.findAll('section.panel').find((panel) => panel.text().includes('运营代建商品草稿'))!
    const fields = section.findAll('label.field')
    const shopInput = fields.find((field) => field.text().includes('店铺 ID'))!.find('input')
    const nameInput = fields.find((field) => field.text().includes('名称'))!.find('input')
    const categoryInput = fields.find((field) => field.text().includes('品类'))!.find('input')
    await shopInput.setValue(7)
    await nameInput.setValue('品类桌灯')
    await categoryInput.setValue('家居')
    const createButton = section.findAll('button').find((button) => button.text().includes('代建草稿'))!
    await createButton.trigger('click')
    await flushPromises()
    expect(vi.mocked(api.createProduct)).toHaveBeenCalledWith(expect.objectContaining({
      shopId: 7,
      name: '品类桌灯',
      category: '家居',
    }))
  })
})

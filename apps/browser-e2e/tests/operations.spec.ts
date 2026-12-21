import { expect, test } from '@playwright/test'
import { expectNoErrors, json, mockApi, signIn, trackPageErrors } from './support'

const OPS = 'http://localhost:5274'

type Column = {
  columnId: number
  name: string
  slug: string
  description: string
  position: number
  status: string
  version: number
  productIds: number[]
}

test.describe('operations web browser flow', () => {
  test('creates, publishes, and assigns a home column', async ({ page }) => {
    await signIn(page, ['platform-operator'], 'ops-browser')
    const errors = trackPageErrors(page)
    let columns: Column[] = [
      {
        columnId: 1,
        name: '首页精选',
        slug: 'home-featured',
        description: '每日推荐',
        position: 1,
        status: 'DRAFT',
        version: 1,
        productIds: [101],
      },
    ]
    let createdBody: Record<string, unknown> | undefined
    let statusBody: Record<string, unknown> | undefined
    let assignBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/content/admin/columns': (route) => json(route, columns),
      'POST /api/content/admin/columns': (route, body) => {
        createdBody = body as Record<string, unknown>
        const input = body as Omit<Column, 'columnId' | 'version' | 'productIds'>
        const created: Column = {
          columnId: 2,
          ...input,
          version: 1,
          productIds: [],
        }
        columns = [...columns, created]
        return json(route, created, 201)
      },
      'POST /api/content/admin/columns/1/status': (route, body) => {
        statusBody = body as Record<string, unknown>
        columns = columns.map((column) =>
          column.columnId === 1
            ? { ...column, status: String((body as { status: string }).status), version: column.version + 1 }
            : column,
        )
        return json(route, columns[0])
      },
      'POST /api/content/admin/columns/1/products': (route, body) => {
        assignBody = body as Record<string, unknown>
        columns = columns.map((column) =>
          column.columnId === 1 && !column.productIds.includes(102)
            ? { ...column, productIds: [...column.productIds, 102] }
            : column,
        )
        return json(route, columns[0])
      },
    })

    await page.goto(`${OPS}/ops/columns`)
    await expect(page.getByRole('heading', { name: '栏目编排' })).toBeVisible()
    await expect(page.getByRole('heading', { name: /首页精选/ })).toBeVisible()

    const createForm = page.locator('form').filter({ has: page.getByRole('button', { name: '创建' }) })
    await createForm.getByPlaceholder('栏目名称').fill('新品首发')
    await createForm.getByPlaceholder('英文标识，如 home-featured').fill('new-arrivals')
    await createForm.getByPlaceholder('栏目说明').fill('每周上新')
    await createForm.getByPlaceholder('排序').fill('2')
    await createForm.getByRole('button', { name: '创建' }).click()
    await expect(page.getByRole('heading', { name: /新品首发/ })).toBeVisible()
    expect(createdBody).toMatchObject({ name: '新品首发', slug: 'new-arrivals', position: 2, status: 'DRAFT' })

    const featured = page.locator('section.card').filter({ hasText: '首页精选' })
    await featured.getByRole('button', { name: '发布' }).click()
    await expect(featured.getByRole('heading', { name: /首页精选/ })).toContainText('PUBLISHED')
    expect(statusBody).toEqual({ status: 'PUBLISHED', expectedVersion: 1 })

    await featured.getByPlaceholder('商品 ID').fill('102')
    await featured.getByRole('button', { name: '添加商品' }).click()
    await expect(featured.getByText('#102')).toBeVisible()
    expect(assignBody).toEqual({ productId: 102, position: 1 })
    await expectNoErrors(page, errors)
  })

  test('merchant sees inventory, stocks in a SKU, and reads the shop overview', async ({ page }) => {
    await signIn(page, ['merchant-owner'], 'merchant-browser')
    const errors = trackPageErrors(page)
    let stock = [
      {
        skuId: 1001,
        productId: 101,
        name: '蘑菇桌灯',
        status: 'ACTIVE',
        ordinaryAvailable: 5,
        seckillAllocated: 0,
        orderReserved: 0,
        sold: 1,
        returned: 0,
        traceableTotal: 5,
      },
    ]
    let movements = [
      {
        id: 1,
        occurredAt: '2026-12-18T10:00:00Z',
        kind: 'STOCK_IN',
        quantity: 10,
        idemKey: 'seed-1',
        referenceId: null,
      },
    ]
    let stockInBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/me/shops': (route) => json(route, [{ shopId: 7, name: '山序器物' }]),
      'GET /api/shops/7/inventory': (route) => json(route, stock),
      'GET /api/shops/7/inventory/1001/movements': (route) => json(route, movements),
      'POST /api/shops/7/inventory/1001/stock-in': (route, body) => {
        stockInBody = body as Record<string, unknown>
        stock = stock.map((row) => ({
          ...row,
          ordinaryAvailable: row.ordinaryAvailable + Number((body as { quantity: number }).quantity),
          traceableTotal: row.traceableTotal + Number((body as { quantity: number }).quantity),
        }))
        movements = [
          ...movements,
          {
            id: 2,
            occurredAt: '2026-12-18T11:00:00Z',
            kind: 'STOCK_IN',
            quantity: Number((body as { quantity: number }).quantity),
            idemKey: String((body as { idemKey: string }).idemKey),
            referenceId: null,
          },
        ]
        return json(route, stock[0])
      },
      'GET /api/shops/7/overview': (route) =>
        json(route, {
          paidOrderCount: 12,
          paidSalesCents: 199000,
          pendingShipmentCount: 2,
          pendingAfterSaleDecisionCount: 1,
          refundingAfterSaleCount: 1,
        }),
    })

    await page.goto(`${OPS}/merchant/inventory`)
    await expect(page.getByRole('heading', { name: '库存与流水' })).toBeVisible()
    await expect(page.getByText('#1001 蘑菇桌灯')).toBeVisible()
    await page.getByRole('button', { name: '选择' }).click()
    await expect(page.getByRole('heading', { name: 'SKU #1001 入库与流水' })).toBeVisible()
    await page.getByLabel('入库数量').fill('3')
    await page.getByLabel('备注').fill('浏览器验收补货')
    await page.getByRole('button', { name: '确认入库' }).click()
    await expect(page.getByText('库存已入账')).toBeVisible()
    expect(stockInBody).toMatchObject({ quantity: 3, reason: '浏览器验收补货' })
    expect(String(stockInBody?.idemKey)).toContain('stock-')

    await page.goto(`${OPS}/merchant/overview`)
    await expect(page.getByRole('heading', { name: '经营概览' })).toBeVisible()
    await expect(page.getByText('已支付订单')).toBeVisible()
    await expect(page.getByText('12', { exact: true })).toBeVisible()
    await expect(page.getByText('¥1990.00')).toBeVisible()
    await expectNoErrors(page, errors)
  })

  test('operator reads report evidence and manages a runtime knowledge document', async ({ page }) => {
    await signIn(page, ['platform-operator'], 'ops-browser')
    const errors = trackPageErrors(page)
    let docs = [
      {
        id: 'KB-001',
        title: '退款到账时效',
        version: '1.0.0',
        status: 'approved',
        reviewed_at: '2026-12-18',
        scope: '售后',
        aliases: ['退款多久到账'],
        sources: [{ path: 'ops/knowledge/manual', symbol: 'manual' }],
        paragraphs: ['原路退回一般 1-3 个工作日到账。'],
      },
    ]
    let createBody: Record<string, unknown> | undefined
    let deletedPath = ''

    await mockApi(page, {
      'GET /api/reports/queue': (route) =>
        json(route, [
          {
            reportId: 55,
            targetType: 'PRODUCT',
            targetId: 101,
            reason: '疑似假货',
            shopId: 7,
            evidenceRef: 'ev-55',
            status: 'SUBMITTED',
          },
        ]),
      'POST /api/reports/55/claim': (route) => json(route, { reportId: 55, status: 'CLAIMED' }),
      'GET /api/reports/55/evidence': (route) =>
        json(route, {
          reportId: 55,
          evidenceRef: 'ev-55',
          content: '商品描述与实物不符',
          attributes: { targetType: 'PRODUCT', shopId: 7 },
        }),
      'GET /api/ai/admin/knowledge': (route) => json(route, { items: docs }),
      'POST /api/ai/admin/knowledge': (route, body) => {
        createBody = body as Record<string, unknown>
        const created = {
          ...(body as Record<string, unknown>),
          id: (body as { id?: string }).id ?? 'KB-002',
          version: '1.0.0',
          status: 'approved',
          reviewed_at: '2026-12-18',
        }
        docs = [...docs, created as (typeof docs)[number]]
        return json(route, created, 201)
      },
      'DELETE /api/ai/admin/knowledge/KB-002': (route) => {
        deletedPath = 'KB-002'
        docs = docs.filter((doc) => doc.id !== 'KB-002')
        return json(route, { deleted: true })
      },
    })

    await page.goto(`${OPS}/ops/reports`)
    await expect(page.getByRole('heading', { name: '举报治理' })).toBeVisible()
    await expect(page.getByText('举报 #55 · PRODUCT #101')).toBeVisible()
    await page.getByRole('button', { name: '领取' }).click()
    await expect(page.getByText('举报 #55 已更新')).toBeVisible()
    await page.getByRole('button', { name: '查看证据' }).click()
    await expect(page.getByText('商品描述与实物不符')).toBeVisible()
    await expect(page.getByText('shopId: 7')).toBeVisible()

    await page.goto(`${OPS}/ai-admin/knowledge`)
    await expect(page.getByRole('heading', { name: '运行时知识库' })).toBeVisible()
    await expect(page.getByText('退款到账时效')).toBeVisible()
    await page.getByLabel('标题').fill('优惠券叠加规则')
    await page.getByLabel('适用范围').fill('优惠券')
    await page.getByLabel('别名（逗号分隔）').fill('券叠加, 同单优惠')
    await page.getByLabel('规则段落（每行一段）').fill('同一订单最多使用一张平台券。\n会员券可与平台券叠加。')
    await page.getByRole('button', { name: '保存并发布' }).click()
    await expect(page.getByText('已保存并合并到知识子 Agent')).toBeVisible()
    await expect(page.getByText('优惠券叠加规则')).toBeVisible()
    expect(createBody).toMatchObject({
      title: '优惠券叠加规则',
      status: 'approved',
      scope: '优惠券',
      aliases: ['券叠加', '同单优惠'],
      paragraphs: ['同一订单最多使用一张平台券。', '会员券可与平台券叠加。'],
    })

    const row = page.locator('tr').filter({ hasText: '优惠券叠加规则' })
    await row.getByRole('button', { name: '删除' }).click()
    await expect(page.getByText('已删除 KB-002')).toBeVisible()
    expect(deletedPath).toBe('KB-002')
    await expectNoErrors(page, errors)
  })

  test('AI admin submits an intervention and compares A2A metrics', async ({ page }) => {
    await signIn(page, ['platform-operator'], 'ops-browser')
    const errors = trackPageErrors(page)
    let actionBody: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/ai/admin/agent-metrics': (route) =>
        json(route, {
          tasks: [
            {
              source: 'browser',
              agent_id: 'knowledge',
              skill: 'answer',
              state: 'completed',
              count: 6,
              avg_duration_ms: 123.4,
            },
            {
              source: 'browser',
              agent_id: 'commerce',
              skill: 'search',
              state: 'failed',
              count: 1,
              avg_duration_ms: 88,
            },
          ],
          events: [{ event_type: 'action.succeeded', count: 3 }],
        }),
      'POST /api/ai/admin/actions': (route, body) => {
        actionBody = body as Record<string, unknown>
        return json(route, { session_id: 'sid-1', action_id: 'act-1', state: 'terminated' })
      },
      'GET /api/ai/admin/agent-events': (route) =>
        json(route, {
          items: [
            {
              event_type: 'action.admin_terminated',
              action_id: 'act-1',
              session_id: 'sid-1',
              status: 'terminated',
            },
          ],
        }),
    })

    await page.goto(`${OPS}/ai-admin/a2a-metrics`)
    await expect(page.getByRole('heading', { name: '灰度对比指标' })).toBeVisible()
    await expect(page.getByRole('cell', { name: 'knowledge' })).toBeVisible()
    await expect(page.getByText('85.7%')).toBeVisible()
    await expect(page.getByText('action.succeeded')).toBeVisible()

    await page.goto(`${OPS}/ai-admin/actions`)
    await expect(page.getByRole('heading', { name: '动作人工干预' })).toBeVisible()
    await page.getByLabel('会话 ID').fill('sid-1')
    await page.getByLabel('动作 ID').fill('act-1')
    await page.getByLabel('目标租户').fill('19')
    await page.getByRole('button', { name: '提交干预' }).click()
    await expect(page.getByRole('heading', { name: '干预结果' })).toBeVisible()
    await expect(page.getByText('action.admin_terminated')).toBeVisible()
    await expect(page.getByText('1 条')).toBeVisible()
    expect(actionBody).toEqual({
      session_id: 'sid-1',
      action_id: 'act-1',
      decision: 'terminate',
      tenant_id: 19,
    })
    await expectNoErrors(page, errors)
  })

  test('merchant role lands on merchant navigation and is refused platform routes', async ({ page }) => {
    await signIn(page, ['merchant-user'], 'merchant-guard')
    const errors = trackPageErrors(page)
    await mockApi(page, {
      'GET /api/me/shops': (route) => json(route, [{ shopId: 7, name: '山序器物' }]),
      'GET /api/shops/7/members': (route) => json(route, []),
    })

    await page.goto(`${OPS}/ops/columns`)
    await expect(page).toHaveURL(/\/forbidden\?redirect=/)
    await expect(page.getByRole('heading', { name: '无权访问' })).toBeVisible()

    await page.goto(`${OPS}/merchant/shops`)
    await expect(page.getByRole('heading', { name: '店铺与成员' })).toBeVisible()
    await expect(page.getByRole('link', { name: '买家消息' })).toBeVisible()
    await expect(page.getByRole('link', { name: '栏目编排' })).toHaveCount(0)
    await expect(page.getByRole('link', { name: '运营助手' })).toHaveCount(0)
    await expectNoErrors(page, errors)
  })

  test('platform operator edits an AI plan with structured fields', async ({ page }) => {
    await signIn(page, ['platform-operator'], 'ops-browser')
    const errors = trackPageErrors(page)
    let posted: Record<string, unknown> | undefined

    await mockApi(page, {
      'GET /api/ai/admin/plans': (route) =>
        json(route, {
          items: [
            {
              ID: 1,
              Name: '月卡',
              PlanType: 'recurring',
              PriceMoney: 29,
              ValidityDays: 30,
              RefreshHours: 5,
              WindowQuotaCent: 100,
              WeekQuotaCent: 200,
              CycleQuotaCent: 300,
              AllowedModels: '[]',
              TierQuota: '{}',
              Status: 0,
            },
          ],
        }),
      'POST /api/ai/admin/plans': (route, body) => {
        posted = body as Record<string, unknown>
        return json(route, { ID: 1, ...(body as Record<string, unknown>) })
      },
    })

    await page.goto(`${OPS}/ai-admin/plans`)
    await expect(page.getByRole('heading', { name: '套餐管理' })).toBeVisible()
    await expect(page.getByText('¥29.00')).toBeVisible()
    await page.getByRole('button', { name: '编辑' }).click()
    await page.getByLabel('套餐名称').fill('月卡升级')
    await page.getByRole('button', { name: '保存修改' }).click()
    await expect(page.getByText('套餐已更新')).toBeVisible()
    expect(posted).toMatchObject({
      ID: 1,
      Name: '月卡升级',
      PlanType: 'recurring',
      PriceMoney: 29,
      ValidityDays: 30,
      WindowQuotaCent: 100,
    })
    await expectNoErrors(page, errors)
  })
})

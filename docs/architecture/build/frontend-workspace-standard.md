# 前端 pnpm Workspace 规格

> 状态：pre-R4 文档规格；未创建 Workspace 或应用，未执行抽取和构建。

## Global Constraints

- 遵守[总体设计](../../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §13/14/16/17 和[资产保存矩阵](../migrations/existing-assets-preservation.md)。根 `pnpm-workspace.yaml`、`package.json` 为后续目标，不在本任务创建。
- pnpm workspace 恰好两个应用：`apps/customer-web`、`apps/operations-web`。消费者购物在 Customer；商家管理、平台管理、AI 运维和经营分析路由在 Operations 按角色与对象权限隔离，禁止第三个 analytics-web。商家主体作为买家购物时使用 Customer，不将商家管理职责迁入 Customer。
- 共享包为 `packages/web/{ui,api-client,auth,telemetry,test-utils}`，迁移已有实现而非复制。根 go.mod 保留，无 go.work；前端抽取不触发 Go 公共包或冻结证据移动。
- engineering 块为唯一机器规范；非产品配置。

```engineering
{
  "manager": "pnpm workspace",
  "apps": ["customer-web", "operations-web"],
  "route_ownership": {
    "shopping": "customer-web",
    "merchant-management": "operations-web",
    "platform-management": "operations-web",
    "ai-operations": "operations-web",
    "analytics": "operations-web"
  },
  "shared_packages": ["ui", "api-client", "auth", "telemetry", "test-utils"],
  "shared_root": "packages/web",
  "duplicate_implementation": "forbidden",
  "generator_versions": "exact pinned; latest forbidden",
  "embed_removal": "after extraction acceptance"
}
```

## Package and dependency boundaries

- `ui` 承载迁出的共享组件/样式；`api-client` 只承载领域客户接口；`auth` 封装 OIDC 会话/角色适配，动态 ShopMember/对象权限仍由服务端权威判定；`telemetry` 接入既有 Trace/Request ID/去 PII 语义；`test-utils` 保存消费者真正共用的 fixtures/fakes。两个应用导入共享包，不相互导入 src，不从共享包反向导入 app。
- 包 exports 明确，API client 不包含任意商城 SQL 或运维 token；`workspace_id` 只表 AI 隔离，不能作为通用买家/店铺所有者。API 生成遵守[契约草案](../../contracts/README.md)，不分配预冻结字段号/线上绑定。
- pnpm 和 Node 精确版本、packageManager、lockfile、Vite/TypeScript/测试工具在物化时统一绑定；CI 用 frozen lockfile，禁动态安装。OpenAPI/TS 与其他生成器必须 exact pinned，禁止 `latest`、范围和浮动 tag。此处不建立脚本或假称已有 pnpm 命令通过。

## Extraction and embed gate

- 源 `services/gateway/web/src/portal` extract 到 Customer，dashboard extract 到 Operations，shared extract 到唯一 packages/web。禁止复制、禁止把现有 Workbench/鉴权重写成“new”能力；原路径在独立抽取验收前保持可用。
- 拆除旧 `go:embed` 前必须验收：旧 URL、鉴权、Portal/Admin/Workbench 行为、共享代码唯一来源、Vite 输出、静态资源/cache/SSE 路由和 Gateway 托管方案。包含 refresh、deep link、未登录/越权、成员撤销、cookie Origin/CSRF、构建资源缺失的负测。保留 dist/dashboard.html 与入口映射，不能只凭首页 screenshot 通过。
- 抽取后选择唯一新静态托管路径并证明端到端可达，再删除旧 embed 引用；不能先删 dist、复制两份 shared 或双维护 URL 实现。CI 工作目录、Docker Context/COPY、go:embed、Buf、Import Guard、scripts、documentation links 按[路径清单](../migrations/path-move-checklist.md)同一迁移更新，冻结证据原文不重写。
- 抽取前现有 `npm --prefix services/gateway/web run verify` 会写 Gateway dist，本次不运行。抽取后的精确 pnpm filter、build/test/Playwright Run、fixture、服务前提和清理只能在新工程物化后确定；文档门禁不是旧或新应用运行验收。

## Tests and delivery

单元、组件和 API-client fake 测试共置 app/package src；跨 Customer/Operations/服务的系统 E2E 放顶层 `tests/e2e`。覆盖响应式、可访问性、角色对象边界和 AI 慢流/断连。Langfuse 与 eval 历史保持原位，不复制评测体系。Phase 3 最小 UI、Phase 7 完整体验，不因完整 UI 后置而推迟最小可用验收。

## Review Focus

| Focus case | Owner | Verification |
|---|---|---|
| 恰好两个应用及唯一 shared 实现 | 前端抽取任务 | manifest/package exports、重复实现负测 |
| 旧 URL、鉴权、Vite 和 go:embed 拆除 | 前端/Gateway 接缝任务 | 新旧入口回归、构建资源缺失和越权 E2E |
| pinned generator 与 frozen lockfile | 契约/构建任务 | 版本清单、再生成 diff 与两个 app 构建 |

后续使用[物化模板](../planning/post-r4-plan-template.md)绑定真实测试类/方法与 Run；当前只有离线文档验证。

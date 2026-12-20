# 前端重建、分析网关与 Agent 后续能力证据（2026-12-18）

基线：`main` @ `cc0655b2`；工作分支：`feat/platform-backlog-execution`。

## 交付范围

1. **前端 workspace 重建**：新增根 `package.json`、`pnpm-workspace.yaml`、`tsconfig.base.json`、`pnpm-lock.yaml`，建立 `packages/web/{api-client,auth,telemetry,ui,test-utils}` 与两个桌面应用：
   - `apps/customer-web`：商城浏览/详情/购物车/结算/订单/售后/优惠券/评价/消息、AI 客服（SSE、确认卡片、`task` 事件状态栏、任务快照恢复）与工作空间页面；OIDC Authorization Code + PKCE 登录。
   - `apps/operations-web`：商家入驻/店铺成员/商品价格/订单发货/售后/评价/消息、平台审核/举报/售后仲裁/履约/秒杀/经营分析，以及 AI 管理资源页与运营助手。
   - Vite 开发代理按资源拆分 Edge/Trade；运营后台把 `/api/shops/:id/(orders|after-sales|reviews)` 在 `/api/shops` 之前路由到 Trade。
   - API 客户端统一解包 Billing 的 `{items}` 列表响应，处理 401、Java/Go 错误体与金额分单位展示。
2. **分析网关鉴权入口**：Gateway 新增 `QUERY_API_ADDR`（默认 `http://127.0.0.1:18120`）与 `/api/analytics/metrics/:metric` GET 代理，要求 Keycloak JWT 且平台角色为 `platform-operator`/`admin`；Compose、Kustomize ConfigMap 与 gateway 出站 NetworkPolicy 同步放行 18120。
3. **Agent A2A 后续能力**：
   - 只读子 Agent 在传输失败、任务失败（非 `user_facing`）或输出 Schema 校验失败时自动重试一次；写 skill 保持单次调用。
   - 管理端新增动作人工干预：`terminate`（终止待确认/暂停/可重试失败动作）、`retry`（重试可重试失败动作）与 `compensate`（当前单步动作无补偿步骤时返回 409 并记录拒绝事件）。子 Agent 对签名 `CallerContext` 中 `source=agent_admin` 且含 `admin` 角色的调用放行管理员动作归属校验，并继续校验工作区与会话一致。
   - 同步架构规格第 14 节 Compose `BILLING_ADMIN_ADDR` 可覆盖配置，并更新 README 进度边界。

## 验证结果

全部通过：

```bash
go test ./pkg/a2a ./services/gateway/... ./services/agent/... ./services/billing/admin ./services/billing/store ./services/analytics/query-api ./deploy/compose ./deploy/kustomize/... -count=1
go vet ./pkg/a2a ./services/gateway/... ./services/agent/... ./services/billing/admin ./services/analytics/query-api ./deploy/compose ./deploy/kustomize/...
pnpm -r test
pnpm -r typecheck
pnpm -r build
git diff --check
```

## 尚未验证的边界

- 未启动 Compose/Keycloak/ClickHouse，也未执行真实浏览器或 Playwright E2E；前端验证范围为工作区单测、类型检查与生产构建。
- `compensate` 当前只覆盖“无补偿步骤”的拒绝路径；多步写操作与真实补偿钩子尚未出现。
- 子 Agent 仍默认挂载在同一 `subagents` 进程，尚未拆分独立部署单元。
- 灰度对比验收、真实模型 E2E、真实支付/履约/退款渠道与全平台 K8s 生产化仍需在后续阶段完成。

## 2026-12-20 后续验收

- Compose/隔离全栈与 Playwright 浏览器 E2E（含真实 Keycloak OIDC 登录）、Kafka→ClickHouse 链路、RocketMQ 秒杀切流/回滚与本地三节点 Kind 实跑已在后续验收补齐，见 [项目收尾验收证据](project-closeout-2026-12-20.md)。
- 仍需部署环境验收：真实模型 API Key E2E、真实支付/履约/退款服务商、正式运营账号登录、生产集群备份与 SLO；Kind 已用临时人类账号完成 `platform-operator` TOTP 注册与 PKCE 登录并访问分析接口 `200`。Agent 多步补偿随首个真正多步写工具接入，`subagents` 默认仍以单进程运行。

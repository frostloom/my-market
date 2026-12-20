# 浏览器 E2E 与隔离真实栈验收（2026-12-18）

基线：`feat/e2e-acceptance`（基于 `main` 合并提交 `2e431e14`，浏览器 E2E 提交 `95d71bed`）；2026-12-20 的真实 OIDC 与隔离全栈补充见文末。

## 交付内容

1. **Playwright 浏览器 E2E 工程（`apps/browser-e2e`）**
   - 接入 pnpm workspace，使用固定版本 `@playwright/test@1.65.2` 与系统 Chrome；Vite 为客户站（5273）与运营站（5274）提供真实开发服务器。
   - 默认套件通过浏览器路由拦截提供确定性 API fixture，覆盖 6 条真实浏览器流程：
     - 客户站：首页栏目 → 商品详情 → 加购 → 购物车 → 结算选择默认地址 → 预览 → 确认 → 订单详情地址快照；
     - 客户站：账户页加载上下文与地址簿，新建地址后列表刷新；
     - 运营站：栏目创建、发布、商品挂载；
     - 运营站：商家库存读取、SKU 入库、经营概览；
     - 运营站：举报领取与证据读取、运行时知识文档新增与删除；
     - 运营站：AI 动作人工干预与灰度对比指标读取。
   - 实栈套件（`playwright.live.config.ts` + `live/*.spec.ts`）：通过环境变量把 Vite 代理指向隔离 Commerce 栈，使用真实 Keycloak 买家 JWT 驱动客户站结算与商家库存页面。
   - `apps/customer-web/vite.config.ts`、`apps/operations-web/vite.config.ts` 支持 `VITE_EDGE_URL`、`VITE_TRADE_URL`、`VITE_GATEWAY_URL`、`VITE_BFF_URL` 覆盖代理目标，默认值保持现有本地 Compose 端口。
   - 浏览器流程暴露并修复 `AdminInterventionPage` 事件计数徽章使用不存在的 `StatusBadge` slot/tone 导致计数不渲染的问题，改为 `status` + `label` 渲染。

2. **隔离真实栈切片**
   - 启动一次性 MySQL 8.0.40（隔离端口 13307，仅挂载 `commerce-init.sql`），用本分支构建的 Edge jar 执行 `CommerceMigration`：应用 29 个迁移（含 Trade V20 收货地址迁移），并用 `commerce-grant.sh` 按迁移推导授权 `commerce`／`trade` 模块账号。
   - 在本机启动真实 Edge（28091）与 Trade（28092）进程，连接隔离 MySQL 与现有 Keycloak realm；通过临时买家／运营 JWT 验证以下链路：
     - 买家通过 Edge 创建地址，经 Trade 加购、带 `addressId` 预览、确认下单、读取订单地址；随后修改地址簿，已确认订单继续返回原地址快照；未知地址返回 404；
     - 运营通过 Edge 创建栏目、挂载已发布商品、发布栏目，买家公开接口读到栏目商品卡片；
     - 商家读取店铺列表、库存与经营概览，入库后库存与流水递增；
     - 运营创建优惠券模板、切换状态并读取模板列表。
   - 启动隔离 subagents 进程（`SUBAGENTS_ROLES=knowledge`，连接隔离 MySQL `ai_gateway_e2e` 与 Redis）：验证 `/admin/knowledge` 强制控制令牌、空列表读取、创建 `KB-001` 后列表可见、删除后列表移除，`knowledge_documents` 表由启动迁移创建。

## 验证结果

- `pnpm -r test`：通过；包含 Vitest 17 项与浏览器 E2E 6 项（chrome headless，1 worker）。
- `pnpm -r typecheck`：通过。
- `pnpm -r build`：客户站与运营站 Vite 生产构建通过。
- `pnpm --filter @my-market/browser-e2e test:live`（设置 `E2E_LIVE_BUYER_TOKEN` 指向隔离栈）：2 项通过，覆盖真实结算地址快照与真实商家库存／概览。
- 隔离栈 HTTP 脚本：`LIVE_COMMERCE_OK`；运行时知识库脚本：`LIVE_KNOWLEDGE_OK`；V20 字段与迁移版本查询确认 `shipping_address_id` 存在、Trade 迁移版本为 `20`。
- `git diff --check`：通过。

复现命令：

```bash
# 确定性浏览器 E2E（自带 Vite 服务器与 API fixture）
pnpm --filter @my-market/browser-e2e test

# 实栈浏览器 E2E：先准备隔离 Edge/Trade 栈并写入种子商品与店铺成员
E2E_LIVE_BUYER_TOKEN='<临时买家 JWT>' \
E2E_LIVE_EDGE_URL='http://127.0.0.1:28091' \
E2E_LIVE_TRADE_URL='http://127.0.0.1:28092' \
pnpm --filter @my-market/browser-e2e test:live
```

## 仍需环境验收的边界

- 截至 2026-12-18 未重建完整多服务 Compose 栈；Kafka → Connect → ClickHouse 对账、RocketMQ 秒杀切流与 Gateway→行为采集链路已在 2026-12-20 隔离全栈补齐（见文末与项目收尾证据）；Agent 上游真实 LLM 回环仍需配置真实 API Key 验收。
- 消费者端真实浏览器 OIDC 授权码 + PKCE 登录、账户上下文与地址簿管理已在 2026-12-20 通过实跑；Kind 已用临时人类账号完成 `platform-operator` 授权、首次 TOTP 注册、PKCE 登录及 `/api/analytics/*` 访问 `200`，正式运营账号首次改密与 TOTP 在部署环境验收。
- 本地三节点 Kind 的 18 个工作负载、HPA／PDB、完整 mTLS 与 Connect→ClickHouse 已在 2026-12-20 实跑；生产集群的备份恢复、SLO 与多副本数据组件仍需目标环境验收。

## 2026-12-20 后续验收

- 真实 Keycloak 授权码 + PKCE 浏览器登录、账户上下文读取与地址簿增删已加入 `apps/browser-e2e/live/oidc-login.spec.ts` 并通过实跑。
- 经营分析隔离全栈、秒杀 RocketMQ 消费/回滚、Kind 18 个工作负载与两条浏览器活链路实跑（含 reconciler 上线后 Gateway `/admin/health` 全绿、OIDC JWKS 出站放行、ClickHouse 嵌套 `context` 展开到主体列）见 [项目收尾验收证据](project-closeout-2026-12-20.md)。

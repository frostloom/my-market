# 平台缺口补齐证据（2026-12-18）

基线：`feat/platform-backlog-execution`（起点 `950c7c31`）；改动已随 PR #8 合并到 `main`（`2e431e14`），后续验收见文末。

## 交付范围

1. **商城与运营后端**
   - 商品审核：`GET /api/products/review-queue` 返回待审商品；运营可用 `shopId > 0` 代商户创建草稿，校验店铺存在。
   - 顾客账户：V8 迁移新增 `customer_profile`、`customer_address`、`customer_favorite`；Edge 提供 `/api/me/context`、`/profile`、`/addresses`、`/favorites`，全部以已验证主体为准，收藏校验商品已发布。
   - 优惠券运营：Trade 提供 `/api/coupons/templates`、模板状态切换、`/instances` 与实例流水查询，支持模板／状态过滤与 500 条上限。
   - 店铺经营：Trade 提供 `/api/shops/{shopId}/inventory`（库存行、流水、入库）、`/api/shops/{shopId}/overview`（已支付订单与销售额、待发货、待决策售后、退款中数量），按店铺权限校验。
   - 举报治理：`GET /api/reports/{reportId}/evidence` 按捕获引用返回目标内容与属性，仅运营角色可读。
   - 内容栏目：V9 迁移新增 `content_column`、`content_column_product`；公开接口 `/api/content/columns` 只返回 `PUBLISHED` 栏目及其中仍为 `PUBLISHED` 的商品卡片；`/api/content/admin/*` 提供栏目 CRUD、状态切换、排序商品增删与乐观版本校验。
   - 经营分析：Query API 新增 `/v1/metrics` 指标目录（14 项指标、维度、单位、质量与样本口径），标量／时间序列／分组查询共享元数据；`sample_count` 同时覆盖标量与分组；Gateway 新增 `/api/analytics/catalog`。
   - 结算收货地址快照：Trade V20 迁移为 `checkout` 新增收货地址列；`CheckoutService` 按买家主体校验 `addressId` 并冻结地址快照，预览快照 JSON、确认落库与后续订单读取都复用同一份快照（地址簿后续修改不影响已确认订单）；不传 `addressId` 的旧请求保持兼容。`commerce-grant.sh` 为 Trade 增加 `customer_address` 只读授权。
2. **浏览器前端与遥测**
   - `packages/web/telemetry` 改为共享异步 envelope，带 `consent` 与白名单字段校验，支持同意开关、微任务批量发送与 Bearer 调用。
   - Gateway 新增 `POST /api/events` 代理到 Behavior Collector `/v1/events:batch`，透传 Bearer 与原始 JSON，413／503 语义及单测覆盖。
   - 客户站接入页面浏览、商品曝光／点击、搜索、优惠券曝光、会话打开与消息发送事件，并提供统计同意横幅与账户页（资料、地址簿、收藏、上下文）；结算页加载地址簿并默认选择默认地址，随预览提交 `addressId` 并展示冻结地址，订单详情展示订单地址快照。
   - 运营站新增／扩展：商品审核队列与代建、栏目编排、优惠券运营、商家经营概览、库存与流水、举报证据、分析指标目录／粒度／样本数／质量、动作人工干预、灰度对比指标、运行时知识库。
3. **Agent A2A**
   - 主 Agent 对同一轮的多个只读子 Agent 工具调用并发执行，部分成功时把成功与失败结果合并回填给模型；全部失败返回统一不可用提示；模型历史仍只保留单个 tool_call/tool_result 对，规避 DeepSeek 多工具历史超时缺陷。
   - 管理端动作干预页按 `session_id` + `action_id` 调用 `/api/ai/admin/actions`（terminate／retry／compensate）并查询动作事件台账。
   - 灰度对比接口 `GET /admin/agent-metrics`（经 `/api/ai/admin/agent-metrics`）按来源／子 Agent／技能／状态汇总任务数、平均耗时与动作事件分布。
   - 运行时知识库：Billing 存储新增 `knowledge_documents` 表；subagents 进程提供控制令牌保护的 `GET/POST /admin/knowledge` 与 `DELETE /admin/knowledge/{id}`，校验文档结构、自动分配 `KB-xxx`、按内容摘要缓存合并语料，已审核文档即时进入知识子 Agent 检索；独立脚本 `services/billing/scripts/knowledge_documents.sql` 保留建表 SQL，启动时 `AutoMigrateKnowledgeDocuments` 同样建表。
   - `SUBAGENTS_ROLES` 支持按 `knowledge,commerce,billing` 子集挂载 Card 与知识管理接口，便于把不同子 Agent 拆成独立进程；默认保持全量挂载。
4. **秒杀运行切换与部署配置**
   - 新增 `deploy/compose/docker-compose.java-seckill.yml`：启用 Trade RocketMQ 秒杀 consumer、缩放旧 Go consumer 为 0、让 `mall-bff` 将 S 凭证读／支付路由到 `trade-service:9091`，渠道开关可覆盖（默认 mock 仅用于本地验证）。
   - 新增 Kustomize 组件 `deploy/kustomize/components/java-seckill`：将 `commerce-config` 的 `ROCKETMQ_SECKILL_CONSUMER_ENABLED` 置为 `true` 并增加 `SECKILL_ORDER_ADDR=trade-service:9091`。
   - 新增 Compose／Kustomize 覆盖测试校验双写互斥与路由目标。

## 验证结果

本轮实际执行结果：

- **Java 全模块测试通过：** `./gradlew :services:commerce:commerce-core:test :services:commerce:edge:test :services:commerce:trade-service:test --offline` → `BUILD SUCCESSFUL`；commerce-core 203 项、edge 149 项、trade-service 550 项，0 失败，trade-service 1 项跳过（既有跳过用例）。新增地址快照后已重新运行并全部通过；`CheckoutHttpTest`、`CheckoutPersistenceTest`、`TradeAnalyticsFactsPersistenceTest` 等测试迁移清单同步加入 V20。
- **Go 改动包测试与静态检查通过：**
  - `go test ./services/agent/... ./services/billing/admin ./services/billing/store ./services/gateway/... ./deploy/compose ./deploy/kustomize/... ./services/analytics/query-api -count=1` 全部通过。
  - `go vet ./services/agent/... ./services/gateway/... ./services/analytics/query-api ./deploy/compose ./deploy/kustomize/...` 通过。
  - `go test ./... -count=1` 中除旧 Go 商城 `services/mall-goods`、`services/mall-order` 的 MySQL 集成测试（未提供 `MARKET_MYSQL_DSN` 与 `deploy/compose/.env`，测试在数据库夹具初始化阶段失败）外，其余 63 个包全部通过；R4 冻结检查 `tests/chaos`（`schema.sql` 保持逐字节一致）通过。
- **前端通过：** `pnpm -r test` 共 23 项通过（telemetry 4、api-client 7、auth 4、ui 2、customer-web 2、operations-web 4）；`pnpm --filter customer-web typecheck` 与 `vite build` 通过；此前全工作区 `pnpm -r typecheck`／`pnpm -r build` 通过，本轮新增页面测试后再次通过 customer-web 类型检查与构建。
- **格式检查通过：** `git diff --check` 无输出。

复现命令：

```bash
./gradlew :services:commerce:commerce-core:test :services:commerce:edge:test :services:commerce:trade-service:test --offline
go test ./services/agent/... ./services/billing/admin ./services/billing/store ./services/gateway/... ./deploy/compose ./deploy/kustomize/... ./services/analytics/query-api -count=1
go vet ./services/agent/... ./services/gateway/... ./services/analytics/query-api ./deploy/compose ./deploy/kustomize/...
pnpm -r test
pnpm -r typecheck
pnpm -r build
git diff --check
```

R4 冻结约束：`services/billing/scripts/schema.sql` 保持 R4 冻结字节不变；运行时知识表通过 `services/billing/scripts/knowledge_documents.sql` 与 subagents 启动时 `AutoMigrateKnowledgeDocuments` 建立。

本轮针对性新增测试：
- Java：`CheckoutAllocationTest`（地址快照冻结、越权地址拒绝、payload 往返）、`TradeMigrationsTest`（V20 地址列）、`ContentColumnControllerTest`、`CustomerAccountControllerTest`、`CouponAdminControllerTest`、`ShopInventoryControllerTest`、`ShopOverviewControllerTest`、`ReportHttpTest`（证据读取）、`ProductControllerTest`／`ProductHttpTest`／`ProductApplicationServiceTest`（审核队列与代建）、`CatalogControllerTest`／`CheckoutAllocationTest`（`merchantId` 契约）。
- Go：`services/analytics/query-api`（目录、分组样本数、时间序列、质量元数据）、`services/gateway/internal/handler`（事件代理、指标目录、知识管理代理）、`services/agent/agent`（并行只读部分成功）、`services/agent/subagents/knowledge`（运行时文档 API、语料合并与检索）、`services/agent/cmd/subagents`（角色过滤）、`services/billing/admin`（`agent-metrics` 路由编译与既有事件测试）、`deploy/compose`（秒杀覆盖）、`deploy/kustomize/components/java-seckill`。
- 前端：遥测 envelope／批量／同意测试、API 客户端域名测试、客户首页栏目与遥测测试、结算页默认地址选择与确认跳转测试、运营后台页面测试（资源页、动作干预、栏目、运行时知识库）。

## 尚未验证／仍需后续环境的边界

- （2026-12-20 已补齐）Compose/隔离全栈、真实浏览器 OIDC 与确定性 Playwright E2E 已执行；Kind 已用临时人类账号完成平台角色 + TOTP 注册/登录并访问分析接口 `200`，正式运营账号在部署环境验收。
- Agent 写操作仍是单步同步执行；`compensate` 当前只覆盖“无补偿步骤”的拒绝路径，多步补偿钩子与断点续跑仍需随首个真正多步写工具接入。管理端动作干预页复用了现有动作接口，需在运行栈中验证。
- 真实支付／物流／退款渠道仍通过 `none`／`mock`／`http` 配置选择；秒杀切流覆盖默认使用 mock 渠道，真实服务商映射、凭据、旧通道 drain 与回滚演练需在部署环境执行。
- （2026-12-20 已补齐）经营分析隔离全栈 live E2E、ClickHouse 落表与 Query API 查询已执行；生产语义对账仍需在目标数据规模下复核。
- 本地三节点 Kind 已完成 18 个工作负载、HPA／PDB、mTLS、reconciler 与 Connect→ClickHouse 实跑；生产集群的多副本数据组件、持久卷、定时备份、SLO 告警与不可变镜像仍需目标环境验收。`SUBAGENTS_ROLES` 已支持进程拆分，但仓库默认仍以单 `subagents` 进程运行。

## 2026-12-20 后续验收

上述浏览器 E2E、经营分析 ClickHouse 链路（含 `context` 主体列展开）、秒杀切换消费/回滚与本地三节点 K8s 18 个工作负载、前端托管、Subagents A2A、秒杀 mTLS 依赖与 reconciler 状态已在后续验收中补齐并完成 Kind 实跑，见 [项目收尾验收证据](project-closeout-2026-12-20.md)。真实服务商凭据、生产集群与正式运营账号按该文档第 7 节在部署环境执行。

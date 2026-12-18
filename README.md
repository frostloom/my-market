# my-market

**一个正在从 Go 算力商城演进为「实体电商 + AI 算力商品 + 安全 AI 客服」的多语言平台。**

保留 Go 的模型网关、路由、计费、Agent 和高并发秒杀，用 Java 建设规则密集的商城与交易核心。浏览器前端按 `docs/design-v2` 视觉基线重建为 pnpm workspace 下的 `apps/customer-web` 与 `apps/operations-web`，共享认证、API 客户端、遥测、UI 与测试工具包。

- [最终成品架构与请求流转图集](docs/architecture/my-market-final-atlas.html)：一个可离线打开的 HTML，内含 12 张交互图。
- [已批准的整体设计](docs/superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md)
- [实施路线图](docs/superpowers/plans/2026-12-01-AI商城平台演进-roadmap.md)

> **当前定位：已有 Go AI／旧商城资产、Java 领域实现、持久化适配器和 HTTP API；两个桌面前端应用与共享包已重建并通过单测、类型检查与构建，真实浏览器 E2E 与业务栈联调仍待验收。** 架构图展示最终目标，不等于全部能力已经部署或通过端到端验收。

## 1. 项目要做什么

### 面向顾客

- 浏览店铺、商品和活动，跨商家加购、报价与结算。
- 同一结算单购买实体商品、AI Credit 充值商品和 Subscription 订阅商品。
- 支付后按履约组处理：实体商品发货，AI 商品给指定且经过授权的 Workspace 发放余额或订阅权益。
- 查询订单、申请订单项级部分售后／退款、领取和使用优惠券。
- 对已购商品评价，与店铺成员私聊，举报不当内容。
- 使用 AI 客服查询商品、订单、售后和活动；有副作用的操作必须预览并经用户明确确认。

### 面向 AI 使用者

- 使用 API Key 调用 OpenAI 兼容的模型接口，支持流式响应。
- 由 Router 选择模型 Provider，Billing 按实际 usage 结算预扣款或订阅额度。
- 管理 Workspace、API Key、余额、订阅与账单，查看模型调用和客服执行记录。

### 面向商家与平台

- 商家申请入驻、管理店铺与成员、维护商品和价格、处理订单与售后。
- 平台审核商家和商品，管理营销活动、券、评价与消息治理。
- 未来在统一设计的前端中查看平台、AI 运营与经营指标，不为每套业务重复建设前端。
- 最终具备 K8s 部署、服务隔离、弹性、监控、告警、备份与故障恢复能力。

商业主线是：

```text
购买实体 / AI Credit / Subscription
  → Java Checkout 生成结算单和商家子订单
  → Payment 确认支付结果
  → 按 FulfillmentGroup 发货或调用 Go Billing 发放权益
  → 用户持 API Key 调用 Gateway
  → Router 返回路由决策，Gateway 访问 Provider
  → Billing 按实际用量结算
```

首版不做平台佣金、商家应收／结算周期／提现、真实渠道分账打款、多币种和跨境税务；订单内金额分摊不是可提现的商家账本。不为技术栈覆盖而重写 Go AI 或秒杀，也不提前拆出独立库存、支付、搜索、通知和私聊微服务。

## 2. 现在已经做到什么

这里区分三种证据：**有领域实现**、**有运行入口／接线**、**有针对特定版本和环境执行过的验收**。它们不能相互替代。

### 2.1 已有的 Go 资产

| 能力 | 当前实现 | 边界与说明 |
| --- | --- | --- |
| AI Gateway | OpenAI 兼容接口、SSE 中继、API Key 鉴权、幂等处理、Redis Lua 限流、Billing／Router 客户端 | Gateway 承载 Provider 请求与响应；Router 不是流量代理。 |
| Router | Provider 配置读取、模型选路、熔断／失败窗口、路由缓存 | 读取 MySQL Provider 配置；失败窗口可使用 Redis，也有内存路径。 |
| Billing | Reserve／Settle／Reverse、充值／退款、订阅、账本、Outbox、对账与恢复 | AI 余额和权益的权威模块。Redis 参与原子预扣与结算；启用批量落账时 Redis 实时余额到 SQL flush 前仍有权威职责，不能理解成每次调用同步提交 MySQL。 |
| Agent | 对话会话、工具调用、确认流程、执行审计、知识／评测与 Langfuse 相关资产 | 会话使用 Redis，会话注册与审计使用 SQL；现有工具能力不等于最终商城工具全部接通。 |
| 旧 Go 商城 | 商品、购物车、订单、支付回调、充值／订阅履约、取消与退款等既有链路 | `mall-bff`、`mall-goods`、`mall-order` 仍在代码和 Compose 中，不是已经退役。 |
| Go 秒杀 | Redis Lua 准入、预留、Outbox、Kafka／RocketMQ 适配、消费者、活动生命周期及恢复／对账 CLI | 新生命周期有显式开关；默认 Compose 仍保留旧路径。不能据此宣称 Go→Java 最终订单切换已完成。 |

这些资产有测试、脚本和历史运行记录。历史 smoke 的通过只对应其记录的版本与环境，不是当前主分支全链路通过的证明。

### 2.2 已建设的 Java 商城与交易能力

| 模块 | 已有源码能力 | 尚未完成的接线／验收 |
| --- | --- | --- |
| 工程与身份 | Java 21／Gradle 根工程、三个应用入口、Security／Health／Telemetry starter、OIDC 主体映射、ShopMember 授权与架构边界测试；Billing Workspace（PERSONAL／ORGANIZATION）成员角色、API Key 归属与按成员／Key 用量归因；Gateway `/api/ai/*` 统一 Keycloak JWT 入口并把已验证 `X-Market-Subject` 转给 Billing；Agent 支持纯 Keycloak 买家与按 Workspace 角色收敛计费工具 | 浏览器前端仍需在重建时接入真实授权码 + PKCE；内部服务委托与生产部署仍按各自 runbook 验证。 |
| 账户／商家／店铺 | 身份与 Workspace 模型、入驻申请和店铺成员规则、Edge JDBC 适配器，以及申请、审批（`/{id}/approve`）、我的店铺 REST 入口 | 浏览器端的完整登录与商家后台交互仍需真实 Keycloak 会话验证。 |
| Catalog／Pricing | 商品草稿、审核／发布状态、价格与可售报价快照、领域测试和 SQL 迁移；`ProductController`／`CatalogController` 已提供 HTTP 入口 | 商品搜索与多品类运营视图未实现。 |
| Inventory | SQL 库存账本、预留、活动分配、释放／归还、movement 记录和对账测试 | 普通结算与秒杀切换仍需完整生产入口、事务编排与跨服务验收。 |
| Cart／Checkout／MerchantOrder | 无券报价／确认、购物车和报价版本检查、跨商家拆单、实体／AI 分履约组、整数分摊、权益类型与受益 Workspace 快照；`CartController`／`CheckoutController`／`OrderController` 已提供 HTTP 入口 | 真实消息与渠道接线未完成前，不能把领域测试当成浏览器全链路下单已通。 |
| Payment／Outbox／Deadline | JDBC 支付记录、幂等回调、支付状态和履约任务同事务、Outbox／Inbox 抽象、SQL 截止扫尾、显式支付渠道选择（`none` 仅回调结算／`mock` 本地验证／`http` 签名建单适配器）、持久化测试 | 默认 `none` 不向外部渠道建单；真实渠道需服务商映射与凭据；普通结算与渠道的跨服务整条运行链未接齐。 |
| Fulfillment | 实体与 AI 履约任务、重试／未知结果处理、稳定履约 ref、Go Billing gRPC 客户端、恢复和持久化测试 | `BILLING_TARGET`／控制令牌缺一即不装配 AI 履约（PHYSICAL 不受影响）；真实物流不能由 Mock 推导。 |
| AfterSale | 订单项级部分售后、数量／金额预算、进行中退款占额、命令幂等、权益退款端口与 SQL 适配；`AfterSaleController`／`AfterSaleQueueController` 已提供 HTTP 入口 | 真实渠道退款未接；退款闭环只在 mock 上验证。 |
| Marketing | 券模板／领券、持久化券账本、Reserve／Commit／Release、到期与退款补券规则及测试；结算用券已实现 | 不代表 Redis 高并发抢券压测已完成。 |
| Review／Messaging／Governance | 已购评价资格、店铺回复授权、SQL 评价与消息存储、动态店铺参与者授权、读游标、举报与审计；Edge 有 WebSocket 接缝 | WebSocket 接口存在不等于完整私聊产品已可用。 |
| Java 秒杀订单边界 | Java `OrderService` gRPC 已实现创建、状态、支付发起、支付回调、单笔/列表查询、未支付取消、未履约退款和 15 分钟超时关单；policy2 general/credit 快照持久化，支付成功原子转售并生成单一实体／AI 履约任务；未履约退款有租约 Worker，成功才 `REFUNDED` 并只回补一次库存；BFF 混合分页可同时返回旧订单与 Java S 订单；设置 `SECKILL_ORDER_ADDR=trade-service:9091` 后，BFF 的 S 凭证状态／找回、支付／取消／退款及回调统一转给 Java，并在 `COMMERCE_ENTRY=java` 下单独保留这些 S 凭证路由 | 秒杀买家与运营入口支持 Keycloak JWT：买家 `sub` 按稳定哈希派生成冻结 policy2 合同沿用的数字 `tenant_id`，运营接口要求 `platform-operator`／`admin` 且拒绝服务身份。Compose 仍默认 `mall-order:9112`，退款执行器默认关闭；尚无真实退款渠道 adapter，支付渠道仍为 mock，旧通道 drain 尚未完成 |

主要源码在 [Commerce Core](services/commerce/commerce-core)、[Trade Service](services/commerce/trade-service) 和 [Commerce Edge](services/commerce/edge)。测试与源码放在同一 Gradle 模块的 `src/test` 中。

### 2.3 前端、分析和部署

| 部分 | 当前已有 | 不能据此宣称 |
| --- | --- | --- |
| 浏览器前端 | `apps/customer-web`、`apps/operations-web` 与 `packages/web/{api-client,auth,telemetry,ui,test-utils}` 已重建，支持 OIDC PKCE、商城购买链路、商家与运营后台、AI 客服确认卡片、工作空间与 AI 管理页面；`docs/design-v2` 保留为视觉基线 | 单测、类型检查与 Vite 构建通过；真实 Keycloak 登录、后端联调与桌面浏览器 E2E 尚未执行，部署工作负载尚未接入 |
| 经营分析 | 事件目录、异步 envelope、14 项 v1 指标、维度、归因和质量规则；Behavior Collector、Kafka Connect→ClickHouse、指标 Query API，以及经网关鉴权的 `/api/analytics/metrics/:metric` 运营查询页面 | query-api live E2E、ClickHouse 数据与看板联调尚未验收 |
| 本地部署 | Go Compose、Keycloak 配置、Java Edge／Trade 的 `commerce` profile、RocketMQ `rocketmq` profile、SQL 迁移与授权脚本 | 三个 Java 单元都已独立部署：Compose 不单独启动 Commerce Core，它作为模块被 Edge 引用。 |
| K8s | 三个 Java 单元的 Deployment／Service、ConfigMap、dev overlay、迁移 Job 骨架与独立 ServiceAccount | 全平台 K8s 交付、多副本 HA、HPA／PDB／mTLS／NetworkPolicy、备份恢复或生产 SLO 已验证。 |

### 2.4 当前最准确的进度结论

项目已不再只是早期的「纯 Go 算力商城」，也不是只有设计文档：Java 交易与商城领域已有实际实现、HTTP 入口和跨模块测试。当前阶段专注 API、交易和部署能力，浏览器前端等待统一设计。

以下内容仍属于后续建设／验收，不应标记为已完成：

- Go 秒杀到 Java Trade 的运行切换：仓库提供显式切流覆盖 `deploy/compose/docker-compose.java-seckill.yml` 与 Kustomize `components/java-seckill`，同时停用旧 Go consumer、启用 Trade RocketMQ consumer 并把 BFF 秒杀支付路由到 Trade gRPC；真实栈上的旧通道 drain、回滚演练与对账证明仍需在部署环境执行（基础 Compose 默认仍保留 `ROCKETMQ_SECKILL_CONSUMER_ENABLED=false` 与旧 `mall-order:9112`）。
- 支付／履约／退款到真实渠道的接线：`BILLING_TARGET` 未配置时 AI 履约不装配；切流覆盖中的渠道默认 mock，真实渠道通过 `http` 适配器与凭据配置接入。
- 经营事件摄取、ClickHouse 语义读模型、指标 Query API 与运营看板的完整运行闭环联调与 live E2E。
- 全平台 K8s 生产化：多副本 HA、HPA／PDB／mTLS／NetworkPolicy、备份恢复与 SLO 尚未验收。
- 浏览器前端真实运行验收：已完成源码重建、单测、类型检查、生产构建与组件级页面测试，仍需真实 Keycloak 会话、支付/确认/售后/商家运营浏览器 E2E 与部署接线。

已具备但曾在此列为「未完成」的项，按当前源码已补齐：Java 购物车／结算／下单／售后／营销的 HTTP 控制器（Trade 14 个、Edge 6 个）、商家审批与店铺成员的 REST 入口、结算用券（`previewWithCoupons` 已实现，缺券连接时拒收而非静默全价）、商城 AI 客服的两阶段 Preview／Confirm 一次性确认令牌。

`docs/superpowers/plans` 中的模板、unchecked checklist 或 `Expected: PASS` 不是执行结果。历史 [R4 冻结结果](docs/evidence/r4-freeze/RESULTS.md) 也明确记录了失败和 carry-over；本文没有把它们改写成当前全绿。本次 README 更新未启动业务栈，前端验证范围见各 workspace 的单测、类型检查与构建命令。

R4 policy2 的 legacy/managed 边界已在 2026-12-12 按设计统一：legacy
timeout/sync 明确返回 `ErrPolicyNotReady`，legacy create 队列对 policy2 做
30 秒有界延后，managed worker 继续独立处理。当前源码的完整
`mall-seckill/...` 回归已通过，证据见
[policy2 resolution](docs/evidence/r4-freeze/policy2-resolution-2026-12-12.md)。
冻结 Manifest 仍是历史基线，必须在干净提交后的 collected re-freeze 中更新。

### 2.5 统一身份、Workspace 与秒杀接线（本轮实现）

- **Keycloak 作为统一身份源。** 浏览器统一使用对外 issuer（本地默认 `http://127.0.0.1:8080/realms/my-market`）与 audience `my-market-api`；Go 与 Java 服务在本地用 RS256/JWKS 验签，Compose 通过 `MARKET_OIDC_JWKS_URI`／`MARKET_OIDC_TOKEN_URL` 和 Spring 的 `SPRING_SECURITY_OAUTH2_RESOURCESERVER_JWT_JWK_SET_URI` 指向容器内 `keycloak:8080`，token 的 issuer 仍与浏览器一致。
- **AI Workspace 与用量归因。** Billing 新增 `workspace_members`（`OWNER`／`DEVELOPER`／`BILLING_VIEWER`）、Workspace 的 `PERSONAL`／`ORGANIZATION` 类型、API Key 签发主体 `created_by_subject_id`，以及账单／事件／Agent 会话／审计的主体 `actor_subject_id` 与 `source`；Gateway `/api/ai/workspaces*` 代理到 Billing admin，从已验证 JWT 写入 `X-Market-Subject`，成员权限由 Billing 重新校验；用量接口按成员和 Key 汇总。
- **Agent 身份分层。** Gateway `/api/ai/assistant/chat` 与 `/api/ai/workspaces/:id/chat` 只接受 Keycloak JWT；纯买家没有 Workspace 时只获得商城工具并使用同一 JWT 调 Trade，Workspace 成员按角色获得计费工具，Owner 可管理成员与 Key，Developer 仅使用只读／确认型工具与 Key，Billing Viewer 仅查看账单与用量。
- **秒杀入口统一。** `mall-bff` 买家路由接受 Keycloak Bearer JWT，并按已验证 `sub` 生成稳定数字 buyer key 适配冻结的 policy2 `tenant_id` 字段；运营 `/api/v1/admin/*` 支持 `platform-operator`／`admin` JWT 并保留旧管理员会话。Keycloak 服务账号不能作为买家或管理员。Billing 表结构以 `services/billing/scripts/schema.sql` 与启动 `AutoMigrate()` 为准。

### 2.6 2026-12-18 平台缺口补齐

- **商城与运营后端契约：** 新增商品审核待审队列与运营代建草稿；顾客账户资料、地址簿、收藏与 `/api/me/context`（V8 迁移）；优惠券模板／实例／流水运营接口；店铺库存、入库流水与经营概览接口；举报证据内容读取；内容栏目编排与首页发布栏目读取（V9 迁移，公开读取只返回已发布商品卡片）；结算地址选择与收货地址快照冻结（Trade V20 迁移，预览、确认、订单读取与页面展示一致）。
- **经营分析：** Query API 新增 `/v1/metrics` 指标目录、`/api/analytics/catalog` 网关入口、标量与分组的 `sample_count`、按小时／天的时间序列、质量与单位元数据；运营分析页接入指标目录、粒度、样本数与返回质量展示。
- **行为遥测：** 浏览器遥测包输出共享异步 envelope（`event_id`、`business_id`、`idempotency_key`、`domain_owner`、`payload` 等），Gateway 新增 `/api/events` 代理到 Behavior Collector `/v1/events:batch` 并透传 Bearer；客户站按同意状态记录页面浏览、商品曝光／点击、搜索、优惠券曝光与消息事件。
- **Agent A2A：** 主 Agent 对同一轮多个只读子 Agent 调用执行并发请求并保留部分成功结果，全部失败返回统一降级提示，同时继续只向模型历史回填单个工具结果以规避上游多工具历史缺陷；新增管理端动作干预页、灰度对比指标接口 `/admin/agent-metrics`、运行时知识文档 CRUD（`knowledge_documents`，审批文档合并进知识子 Agent 语料）与 `SUBAGENTS_ROLES` 角色拆分开关。
- **部署与页面：** 新增栏目编排、优惠券运营、商家库存／概览、动作干预、灰度对比、运行时知识库页面及对应 API 客户端方法；新增 Java 秒杀切流 Compose 覆盖、Kustomize 组件与覆盖测试。验证结果与未验证边界见 [平台缺口补齐证据](docs/evidence/platform-backlog-2026-12-18.md)。

## 3. 最终架构与当前目录

### 最终职责划分

| 部署单元／模块 | 最终职责 |
| --- | --- |
| Commerce Edge（Java） | 对外商城入口、认证主体解析、聚合／协议适配；不持有交易账本。 |
| Commerce Core（Java） | Account／Merchant／Shop／ShopMember、Catalog／Pricing、Marketing、Review、Messaging／Governance。 |
| Trade Service（Java） | Cart／Inventory／Checkout／MerchantOrder／Payment／Fulfillment／AfterSale／Reconciliation／Outbox。API 与 Worker 复用领域规则。 |
| Gateway／Router／Agent／Billing（Go） | AI 请求数据面、路由决策、受控助手、AI 计费与权益权威，保留而不重写。 |
| Seckill（Go） | 活动分配库存和高并发预留；最终订单、支付与退款属于 Java Trade。 |
| 统一 Web | `apps/customer-web` 与 `apps/operations-web` 按 `docs/design-v2` 视觉基线重建，共享 `packages/web/*`；部署接线与真实浏览器 E2E 按证据文档验收。 |

### 不变的设计原则

- **一个聚合只有一个写权威。** 不让 Java 与 Go 双写同一订单／库存，Java 不直接写 Billing 表。
- **身份维度不混用。** Keycloak `sub`、buyer、merchant、shop 和 AI workspace 各有含义；实体购物不强制建立 AI Workspace，动态店铺权限由权威成员关系确定。
- **本地验签，不每次远程登录校验。** Keycloak 负责身份，领域服务负责对象权限；服务发现和 mTLS 不替代应用授权。
- **SQL 保存持久业务事实，Redis 参与短状态和原子准入。** AI 域也使用 Redis：Gateway 限流、Billing 预扣／结算／可选 Key 缓存、Agent 会话、Router 可选失败窗口。
- **RocketMQ 运业务任务，Kafka 运事实。** 不双发同一任务或自动跨 MQ 回退；至少一次投递靠稳定业务 ID、事务和幂等收敛。
- **未知结果不是失败。** 支付、退款和权益发放超时后使用同一业务 ref 查询／重试；消息只唤醒，SQL 状态、版本和截止时间决定是否执行。
- **金额用人民币整数分。** 商品／价格／优惠／运费／权益／支付分摊形成不可变快照；已退与在途退款同时计入预算。
- **AI 不直接操作商城数据库。** 最终写工具先预览，再用绑定主体／对象／命令哈希／版本／有效期的令牌确认；自然语言“是”不能替代授权。
- **分析不阻塞在线交易。** Langfuse 用于 LLM 观测／评测，Prometheus／Grafana 用于运行监控，业务 ClickHouse 用于 OLAP，三者不混为一套系统。

最终设计要求按数据所有权隔离 Schema／账号。**当前本地 Compose 并非该最终隔离形态**：Java 使用同一个 `commerce` 数据库，以表权限区分账号，部分 Core 持久化适配器仍运行在 Edge 内；这也是目标图与当前部署不能画等号的原因。

### 仓库地图（实际路径，不是未来目录示意）

```text
services/
  gateway/ router/ agent/ billing/ 保留的 Go AI 服务
  mock-provider/                  测试上游，不是真实支付或生产模型渠道
  mall-bff/ mall-goods/ mall-order/ 仍保留的旧 Go 商城
  mall-seckill/                   保留的 Go 秒杀 API／消费者／CLI
  commerce/
    edge/ commerce-core/ trade-service/  Java 模块
libs/go/ libs/java/                身份、内部调用、观测等公共接缝
contracts/ gen/go/                跨语言契约与生成物
pkg/proto/                       既有 Billing 契约
analytics/                       事件与经营指标规格
benchmarks/ eval/ tools/           冻结基准契约、客服回归数据与工程校验工具
deploy/                          Compose、Docker、Keycloak、Kustomize、Langfuse
scripts/ tests/e2e/               启动／验证脚本与跨服务测试
docs/                            设计、领域规格、当前计划与验收证据
```

保留目录是为了保护已有行为、Git 历史和验收资产；不能因为最终设计按领域组织目录，就说这些服务已经搬迁或退役。

## 4. 如何阅读最终图集

下载或直接打开 [my-market-final-atlas.html](docs/architecture/my-market-final-atlas.html)。GitHub 文件页不执行其中的交互脚本，需要下载后用现代浏览器打开。

- 架构总图作为封面。
- 左侧保留窄“图集”入口，桌面悬停展开、移开收起，触屏点击切换。
- 目录覆盖在图上，不长期挤占画布；可切换其他图，图内保留缩放、节点说明和导出。
- 所有读图资源内嵌，无需配套目录或联网。

内含：架构总图、AI 数据与基础设施、登录与领域授权、购物报价与结算、支付与分履约、秒杀到最终订单、AI 推理与计费、安全商城 AI 客服、部分售后与退款、评价与私聊、事件与经营分析、K8s 部署与治理，共 12 张。

## 5. 开发与本地启动

### 工具链

- Go：以 [go.mod](go.mod) 为准，当前声明 `1.26.0`。
- Java 21；使用仓库 `./gradlew`，版本集中在 [Gradle catalog](gradle/libs.versions.toml)。
- 集成／持久化测试需要 Docker 和相应一次性测试依赖；不要指向真实业务数据库。

### 先看代码与做本地校验

从仓库根目录执行，以下是入口说明，不是本次已执行结果：

```bash
# Go 编译；本机已有 CGO 兼容约束
CGO_ENABLED=0 go build ./...

# Java 工程和测试；Testcontainers 类测试可能要求 Docker
./gradlew projects
./gradlew test --console=plain

# 构建规则、契约与计划规格门禁
make build-check
make proto-check
make verify-platform-plans
```

`make proto-check` 在缺工具时会安装 Makefile 固定版本的生成工具。`make verify-platform-plans` 验证文档和计划规则，不证明商城业务运行成功。

浏览器前端当前已移除。统一设计完成后再重新建立工具链、页面、端到端测试与部署接线。

### Compose 是本地开发栈，不是成品验收按钮

先复制模板并填写本地配置，不提交 `.env`：

```bash
cp deploy/compose/.env.example deploy/compose/.env
# 阅读并填写模板要求的本地令牌与密钥

# 仅在自己的隔离开发环境启动，避免端口或数据卷冲突
docker compose -f deploy/compose/docker-compose.yml \
  --profile infra --profile ai --profile mall --profile commerce up -d --build
```

当前入口：AI Gateway `18080`、旧 Go BFF `18090`、Java Edge `18091`、Java Trade `18092`、Keycloak `8080`；这些是本地 Compose 映射，不是固定生产拓扑。

需要知道：

- `mall` 仍启用旧 Go 商品／订单／BFF；`commerce` 启动 Flyway 迁移任务（`commerce-migrate`）、表权限授权（`commerce-grant`）、Edge 和 Trade，未部署独立 Core。
- Java SQL 迁移由 `commerce-migrate` 用 Flyway 执行（每模块一张 history 表，二次运行即 no-op），随后由 `commerce-grant.sh` 按迁移推导表归属并授予账号权限。
- `rocketmq` profile 提供本地 5.5.1 Broker／Namesrv／Proxy；它独立于冻结的 R4 验证 Broker，不共用镜像 tag、集群名或数据卷。启动 Broker 不等于 Java Outbox 已投递，`ROCKETMQ_SECKILL_CONSUMER_ENABLED` 默认仍为 `false`。
- liveness 仅说明进程存活；readiness、授权、业务调用、持久化与故障恢复需分别验证。
- 旧 Kafka 通道仍有默认配置；最终 RocketMQ 路径必须经过显式切换、drain、验证和回滚，不能只改环境变量就宣布完成。
- 不使用 `down -v`、清空 Redis 或删除历史订单／消息来制造“验收通过”。

旧链路 smoke 和 R4 私有验证脚本保留在 [scripts](scripts)。它们会访问或修改测试栈，不是普通只读检查。订单测试的隔离 Schema 流程见 [run-order-tests.sh](scripts/run-order-tests.sh)；R4 验证入口见 [r4-verify-stack.sh](scripts/r4-verify-stack.sh)，运行前应先确认资源所有权和环境。

## 6. 测试与证据如何理解

| 层次 | 作用与当前边界 |
| --- | --- |
| 领域／组件测试 | 验证规则、状态机、授权和幂等；Mock／内存端口不证明真实服务接线。 |
| SQL／Testcontainers 测试 | 验证特定持久化适配器和并发约束；履约持久化测试虽用真实 MySQL 和 gRPC 传输，服务端仍为 FakeBillingService；券持久化测试未验证真实 Redis 抢券。 |
| `tests/e2e` | 存在旧充值／秒杀兼容测试，未设置 `MARKET_E2E_BASE_URL` 时跳过；跳过不是端到端通过。 |
| `apps/browser-e2e` | Playwright + 系统 Chrome 驱动客户站与运营站；默认套件使用确定性 API fixture（6 条流程），`test:live` 通过 `E2E_LIVE_BUYER_TOKEN` 对接真实栈（2 条流程）。证据见 [浏览器 E2E 与隔离真实栈验收](docs/evidence/e2e-acceptance-2026-12-18.md)。 |
| CI `mall` | 测试所列 Go 普通商城与公共包，不是所有秒杀／全平台测试的统称。 |
| CI `ai-gateway` | 执行 AI 域与公共 Go 测试（网关、计费、路由、Agent、Mock Provider、analytics、connectors、libs/go、pkg、tools），以及 `tools/verify` 与 `scripts` 脚本测试。 |
| CI `polyglot-build` | 构建规则、Gradle 工程解析、Java 测试与计划文档门禁；不是完整商城验收。 |
| 冻结／性能／故障记录 | 必须同时看版本、环境、命令、实际结果、跳过项和缺失项，不把历史或占位记录当成当前运行结果。 |

## 7. 文档地图

| 想了解 | 入口 |
| --- | --- |
| 最终产品架构与 12 张请求／部署图 | [单文件 Archify 图集](docs/architecture/my-market-final-atlas.html) |
| 目标、技术边界、非目标和总体决策 | [AI 商城平台整体设计](docs/superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) |
| 建设阶段与验收顺序 | [Roadmap](docs/superpowers/plans/2026-12-01-AI商城平台演进-roadmap.md) |
| 各阶段计划约束 | [plans](docs/superpowers/plans) — Roadmap、R4 前设计与验收准备及后续计划模板 |
| Checkout、商家子订单、库存、履约与退款模型 | [Commerce 聚合模型](docs/specs/commerce-aggregate-model.md) |
| 订单、支付、履约、售后、券、评价和消息状态 | [状态机](docs/specs/state-machines.md) |
| 用户／商家／店铺／Workspace 身份关系 | [身份模型](docs/specs/identity-workspace-model.md) |
| 领域权限规则 | [授权矩阵](docs/specs/authorization-matrix.md) |
| Go 商城的 REST/gRPC 契约、DDL、时序与验收 | [spec](docs/spec) — `api-contract` / `db-schema.sql` / `sequences` / `acceptance` / `adr` |
| 契约设计与实际 Proto | [契约说明](docs/contracts/README.md) · [contracts](contracts) |
| 经营事件、指标与质量规则 | [analytics](analytics) |
| Java／K8s 工程标准 | [工程规格](docs/architecture/build) |
| AI 客服回归数据 | [eval](eval/README.md) — `cases` / `intent-suite` / `contracts` |
| R4 历史冻结及未完成项 | [冻结结果](docs/evidence/r4-freeze/RESULTS.md) |

**`docs/spec` 与 `docs/specs` 的分工**：`docs/spec`（单数）是 Go 商城 R4 的契约与验收基线；`docs/specs`（复数）是 Java 新平台（Commerce/Trade/Edge）的领域模型与状态机。两者服务不同代码基线，不合并。

最终图集只有一份固定版本；现行规格、ADR、测试和验收证据保留在仓库中，需要复核已清理的历史评测与旧文档时使用 Git 历史。

## License

[MIT](LICENSE)

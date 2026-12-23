# my-market

**一个正在从 Go 算力商城演进为「实体电商 + AI 算力商品 + 安全 AI 客服」的多语言平台。**

保留 Go 的模型网关、路由、计费、Agent 和高并发秒杀，用 Java 建设规则密集的商城与交易核心。浏览器前端按 `docs/design-v2` 视觉基线重建为 pnpm workspace 下的 `apps/customer-web` 与 `apps/operations-web`，共享认证、API 客户端、遥测、UI 与测试工具包。

## Agent communication

Agents working in `my-market`, including every branch and worktree of this repository, communicate with the user in English by default: replies, progress updates, questions, and summaries. Keep code, commands, paths, identifiers, and quoted text in their original form. This rule applies only to the `my-market` repository and its branches and worktrees; other repositories keep their own instructions.

- [最终成品架构与请求流转图集](docs/architecture/my-market-final-atlas.html)：一个可离线打开的 HTML，内含 12 张交互图。
- [已批准的整体设计](docs/superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md)
- [实施路线图](docs/superpowers/plans/2026-12-01-AI商城平台演进-roadmap.md)

> **当前定位：已有 Go AI／旧商城资产、Java 领域实现、持久化适配器、HTTP API 与重建后的桌面前端；确定性浏览器 E2E、隔离真实栈、经营分析链路、秒杀切换消费/回滚与本地三节点 K8s 高可用均有可复现证据，汇总见 [项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md)，本地缺口补验见 [本地验收缺口补齐证据](docs/evidence/local-acceptance-gaps-2026-12-21.md)，前端完善与接口对齐见 [前端完善与接口字段对齐证据](docs/evidence/frontend-completion-2026-12-21.md)，前端剩余缺口补齐与 Kind 多副本验证见 [前端剩余缺口补齐证据](docs/evidence/frontend-remaining-gaps-2026-12-21.md)（PR #12 已合并至 `main` @ `fb31d50e`），剩余生产就绪项见 [剩余生产就绪项补齐证据](docs/evidence/remaining-production-readiness-2026-12-21.md)，本轮收尾项见 [剩余缺口收尾证据](docs/evidence/remaining-gaps-closeout-2026-12-21.md)，收尾后生产就绪与产品补齐见 [收尾后生产就绪与产品补齐证据](docs/evidence/post-closeout-production-readiness-2026-12-22.md)。** 架构图展示最终目标；实际运行验收范围以证据文档列出的环境、版本与命令为准。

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
| Agent | 对话会话、工具调用、确认流程、执行审计、知识／评测与 Langfuse 相关资产 | 会话使用 Redis，会话注册与审计使用 SQL；商城工具按买家和 Workspace 角色分层接入，完整工具清单以源码与验收证据为准。 |
| 旧 Go 商城 | 商品、购物车、订单、支付回调、充值／订阅履约、取消与退款等既有链路 | `mall-bff`、`mall-goods`、`mall-order` 仍在代码和 Compose 中，不是已经退役。 |
| Go 秒杀 | Redis Lua 准入、预留、Outbox、Kafka／RocketMQ 适配、消费者、活动生命周期及恢复／对账 CLI | 新生命周期使用显式开关；默认 Compose 保留旧路径，切换覆盖、隔离消费/回滚与部署步骤见 [项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md)。 |

这些资产有测试、脚本和历史运行记录。历史 smoke 的通过只对应其记录的版本与环境，不是当前主分支全链路通过的证明。

### 2.2 已建设的 Java 商城与交易能力

| 模块 | 已有源码能力 | 验收状态与部署边界 |
| --- | --- | --- |
| 工程与身份 | Java 21／Gradle 根工程、三个应用入口、Security／Health／Telemetry starter、OIDC 主体映射、ShopMember 授权与架构边界测试；Billing Workspace（PERSONAL／ORGANIZATION）成员角色、API Key 归属与按成员／Key 用量归因；Gateway `/api/ai/*` 统一 Keycloak JWT 入口并把已验证 `X-Market-Subject` 转给 Billing；Agent 支持纯 Keycloak 买家与按 Workspace 角色收敛计费工具 | 客户站已通过真实 Keycloak 授权码 + PKCE 浏览器登录；内部服务委托与生产部署按各自 runbook 验收。 |
| 账户／商家／店铺 | 身份与 Workspace 模型、入驻申请和店铺成员规则、Edge JDBC 适配器，以及申请、审批（`/{id}/approve`）、我的店铺 REST 入口 | 客户站真实 Keycloak 会话、账户上下文与地址簿增删已通过实栈浏览器验收；商家后台真实会话按操作账号验收。 |
| Catalog／Pricing | 商品草稿、审核／发布状态、价格与可售报价快照、商品品类（`V16__product_category.sql`）、领域测试和 SQL 迁移；`ProductController`／`CatalogController` 提供 HTTP 入口，目录搜索支持 `q`／`category`／`kind`／`shopId`／排序分页，运营端提供 `GET /api/products/operations` 多品类聚合与筛选；客户站、商家商品页与运营商品页已接入品类筛选和展示 | 目标生产集群应用 `V16` 迁移后生效；本轮测试覆盖领域、持久化、HTTP 与前端单测。 |
| Inventory | SQL 库存账本、预留、活动分配、释放／归还、movement 记录和对账测试 | 普通结算已由隔离栈与浏览器实栈验收；秒杀切换通过 Compose 渲染与隔离 RocketMQ 消费/回滚验证。 |
| Cart／Checkout／MerchantOrder | 无券报价／确认、购物车和报价版本检查、跨商家拆单、实体／AI 分履约组、整数分摊、权益类型与受益 Workspace 快照；`CartController`／`CheckoutController`／`OrderController` 已提供 HTTP 入口 | 隔离栈与浏览器实栈已覆盖加购、带地址快照结算预览、确认下单与订单读取。 |
| Payment／Outbox／Deadline | JDBC 支付记录、幂等回调、支付状态和履约任务同事务、Outbox／Inbox 抽象、SQL 截止扫尾、显式支付渠道选择（`none` 仅回调结算／`mock` 本地验证／`http` 签名建单适配器）、持久化测试 | `none`／`mock`／`http` 渠道契约与测试通过；生产部署配置真实服务商端点与凭据。 |
| Fulfillment | 实体与 AI 履约任务、重试／未知结果处理、稳定履约 ref、Go Billing gRPC 客户端、恢复和持久化测试 | `BILLING_TARGET`／控制令牌在 AI 履约时成对配置；物理履约按 `http` 渠道配置真实物流端点与凭据。 |
| AfterSale | 订单项级部分售后、数量／金额预算、进行中退款占额、命令幂等、权益退款端口与 SQL 适配；`AfterSaleController`／`AfterSaleQueueController` 已提供 HTTP 入口 | `none`／`mock`／`http` 退款渠道适配器与签名契约测试通过；生产部署配置真实退款供应商端点与凭据。 |
| Marketing | 券模板／领券、持久化券账本、Reserve／Commit／Release、到期与退款补券规则及测试；结算用券已实现 | Redis 高并发抢券压测列为后续性能验收项。 |
| Review／Messaging／Governance | 已购评价资格（含实拍图片）、店铺回复授权、SQL 评价与消息存储、动态店铺参与者授权、读游标、举报与审计；Edge 提供一次性票据 WebSocket、共享事件中继与媒体上传/读取服务，客户站和运营站消息页接入实时消息刷新与 5 秒轮询兜底 | 消息持久化历史为权威数据源，WebSocket 与跨副本事件只推送已提交消息；媒体上传仅支持不超过 2 MiB 的 PNG／JPEG／WebP／GIF 图片，默认存 MySQL `MEDIUMBLOB`，配置 `MARKET_MEDIA_STORAGE=s3` 后可切换 MinIO/S3 并保留 `/api/media/<id>` 与 CDN 接入 |
| Java 秒杀订单边界 | Java `OrderService` gRPC 已实现创建、状态、支付发起、支付回调、单笔/列表查询、未支付取消、未履约退款和 15 分钟超时关单；policy2 general/credit 快照持久化，支付成功原子转售并生成单一实体／AI 履约任务；未履约退款有租约 Worker，成功才 `REFUNDED` 并只回补一次库存；BFF 混合分页可同时返回旧订单与 Java S 订单；设置 `SECKILL_ORDER_ADDR=trade-service:9091` 后，BFF 的 S 凭证状态／找回、支付／取消／退款及回调统一转给 Java，并在 `COMMERCE_ENTRY=java` 下单独保留这些 S 凭证路由 | 秒杀买家与运营入口支持 Keycloak JWT：买家 `sub` 按稳定哈希派生冻结 policy2 合同沿用的数字 `tenant_id`，运营接口要求 `platform-operator`／`admin` 且拒绝服务身份。基础 Compose 默认保持旧 `mall-order:9112` 权威并关闭 Trade RocketMQ 消费；切流覆盖将旧 Go consumer 缩到 0、启用 Trade consumer 并把 BFF 秒杀路由转给 Trade gRPC，隔离栈已验证消费、毒消息落库与关闭消费者回滚。 |

主要源码在 [Commerce Core](services/commerce/commerce-core)、[Trade Service](services/commerce/trade-service) 和 [Commerce Edge](services/commerce/edge)。测试与源码放在同一 Gradle 模块的 `src/test` 中。

### 2.3 前端、分析和部署

| 部分 | 当前已有 | 验收范围与边界 |
| --- | --- | --- |
| 浏览器前端 | `apps/customer-web`、`apps/operations-web` 与 `packages/web/{api-client,auth,telemetry,ui,test-utils}` 已重建，支持 OIDC PKCE、商城购买链路、订单物流轨迹、商家与运营后台、商家草稿商品编辑与预览、秒杀活动创建、AI 客服确认卡片、工作空间与 AI 管理页面、工作空间兑换/退订/购买结算；`docs/design-v2` 保留为视觉基线 | 单测、类型检查、Vite 构建与 Playwright 浏览器测试通过；实栈覆盖结算地址快照、商家库存/概览、真实 Keycloak 授权码 + PKCE 登录与地址簿管理，以及 Kind 客户站与运营站浏览器实跑。Kind 已用临时人类运营账号完成 `platform-operator` 授权、首次 TOTP 注册与 `/api/analytics/*` 验收。 |
| 经营分析 | 事件目录、异步 envelope、14 项 v1 指标、维度、归因和质量规则；Behavior Collector、Kafka Connect→ClickHouse、指标 Query API，以及经网关鉴权的 `/api/analytics/metrics/:metric` 运营查询页面 | 隔离全栈与 Kind 已验证 Gateway→Collector→Kafka→Connect→ClickHouse 行为链路、Trade 结算事实→ClickHouse、Query API 目录与分组样本查询及管理代理；`0004_context_columns.sql` 与 Sink `input_format_json_read_objects_as_strings=1` 将嵌套 `context` 展开到 `subject_id`、`session_id` 等列。 |
| 本地部署 | Go Compose、Keycloak 配置、Java Edge／Trade 的 `commerce` profile、RocketMQ `rocketmq` profile、SQL 迁移与授权脚本 | 三个 Java 单元都已独立部署：Compose 不单独启动 Commerce Core，它作为模块被 Edge 引用。 |
| K8s | Kustomize base 声明 18 个应用工作负载（Java 3 个、Go/AI/分析 10 个含 reconciler、subagents、秒杀 API 与 legacy 消费者、customer-web 与 operations-web），每个工作负载具备 Deployment／Service／ServiceAccount／PDB／HPA／NetworkPolicy；Kind 冒烟 overlay 另含 MySQL、Keycloak、RocketMQ、Redis、Kafka、ClickHouse 与 Kafka Connect | 本地三节点 Kind 实跑验证 18 个应用工作负载 2/2 Ready、18 PDB／HPA、28 NetworkPolicy、6 张 mTLS 证书、节点反亲和／drain／滚动更新／HPA／持续负载；前端静态资源与 `/api` 代理、subagents 三个 Agent Card、秒杀 API mTLS 依赖、消费者 `/status`、Gateway `/admin/knowledge` 与 `/admin/health` 全绿、reconciler `/status` 与 Kafka Connect→ClickHouse 落数均实测；生产集群按部署环境验收。 |

### 2.4 当前收尾状态

项目已覆盖「Go AI 服务 + Java 商城交易 + 重建前端 + 经营分析 + 容器与 K8s 部署」的代码、清单、测试和分环境运行证据。当前收尾状态按可复现证据收敛为：

- **已运行验收：** 浏览器确定性 E2E 10 条与实栈 6 条（结算地址快照、商家库存／概览、真实 Keycloak 授权码 + PKCE 登录与地址簿增删、运营审批/商品审核与经营分析），外加 Kind 客户站与运营站浏览器实跑；隔离全栈 Behavior Collector→Kafka→Connect→ClickHouse 行为与结算事实对账，Kind 实跑核验新写入的行为与事实主体列；Query API 14 项指标目录、标量/分组样本查询与经 TOTP 运维员令牌访问的网关分析目录／指标；隔离 RocketMQ 秒杀消费、毒消息落库与关闭消费者回滚；本地三节点 Kind 18 个应用 Deployment 2/2、PDB／HPA／NetworkPolicy／6 张 mTLS 证书、节点 drain、滚动更新、10 分钟持续负载、前端静态托管与 API 代理、subagents A2A、秒杀 mTLS 依赖、reconciler 对账、OIDC JWKS 出站放行与 Gateway→Connect→ClickHouse 实跑；`none`／`mock`／`http` 支付、物流、退款渠道契约测试。汇总与命令见 [项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md)。本地缺口 API 活测试（11 个子测试）与运营站浏览器活测试（3 条）已在 Kind 实跑通过，见 [本地验收缺口补齐证据](docs/evidence/local-acceptance-gaps-2026-12-21.md)。
- **已通过清单门禁与 Kind 实跑：** 18 个应用工作负载（新增 subagents、reconciler、mall-seckill、mall-seckill-consumer、customer-web、operations-web）、Trade HTTP 渠道环境与密钥引用、Kafka Connect 与 ClickHouse 初始化、秒杀切流组件删除 legacy 消费者，均通过 `kubectl kustomize` 渲染、`go test ./deploy/compose ./deploy/kustomize/...` 与 Kind 集群服务端 `--dry-run=server`（159 个对象）；对应镜像已全部构建、`kind load` 并应用到 `my-market-smoke` 完成运行态验收。
- **部署时接入：** Kind 重建时先从仓库 `analytics/clickhouse/migrations`（含 `0004_context_columns.sql`）与 `analytics/connectors` 文件创建 `clickhouse-schema`、`analytics-connectors` ConfigMap；首次 apply 后通过 Keycloak Admin API 把 `commerce-edge-service` 的真实 secret 写入 `gateway-tokens`，后续 apply 过滤 `kind: Secret` 防止占位 Secret 覆盖真实密钥；支付、物流、退款按 `http` 渠道配置真实供应商端点、密钥和出口策略；`BILLING_TARGET` 与控制令牌成对配置后启用 AI 履约；秒杀切流按 runbook 先停用 `SECKILL_MANAGED_INGRESS`、运行 `seckillctl managed-drain` 确认计数归零，再应用切流覆盖并保留回滚步骤。
- **按目标环境验收：** 生产 K8s 集群的多节点资源、托管数据组件、定时备份、告警与 SLO 按 `deploy/kustomize/PRODUCTION.md` 在部署环境验收；仓库提供 `components/order-worker`、`components/mysql-backup`、镜像 digest 校验脚本、生产清单预检 `scripts/verify-prod-manifest.py` 与汇总入口 `scripts/prod-k8s-acceptance.sh`，以及 ClickHouse 升级 Runbook；隔离 MySQL 备份恢复演练已实测（备份 0.162 s／恢复 0.155 s／表行数一致）；Kind 已用临时人类账号验证平台角色 + TOTP + PKCE 登录与分析接口，部署环境正式运营账号通过 `scripts/dev/provision-operator.sh` 开通后验收；Agent 多步补偿已随 `batch_add_to_cart` 接入，秒杀 managed-drain 与切流回滚已通过隔离真实 cohort 及 Compose／Kustomize 断言演练。

已具备的模块：Java 购物车／结算／下单／售后／营销的 HTTP 控制器（Trade 14 个、Edge 6 个）、商家审批与店铺成员的 REST 入口、结算用券（`previewWithCoupons` 已实现，缺券连接时拒收而非静默全价）、商城 AI 客服的两阶段 Preview／Confirm 一次性确认令牌。

`docs/superpowers/plans` 中的模板、unchecked checklist 或 `Expected: PASS` 属于计划文档，执行结果以各证据文档记录的实际命令和输出为准。历史 [R4 冻结结果](docs/evidence/r4-freeze/RESULTS.md) 保留失败和 carry-over 记录，R4 冻结字节约束继续生效。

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

### 2.7 2026-12-20 项目收尾验收

- **浏览器与 OIDC：** 新增 `apps/browser-e2e/live/oidc-login.spec.ts`，通过真实 Keycloak 授权码 + PKCE 完成买家登录、账户上下文读取与地址簿增删；`apps/browser-e2e` 类型检查覆盖 live 套件。
- **经营分析隔离全栈：** 在独立 MySQL/Redis/Kafka/ClickHouse/Connect 与当前代码构建的 Billing、Behavior Collector、Query API、Subagents、Gateway、Edge、Trade 上验证行为事件与结算事实落 ClickHouse、指标查询与网关管理代理。
- **秒杀 RocketMQ 消费修复：** 隔离 Broker 验收发现 `SimpleConsumer.receive` 第二参数误用 `awaitDuration`、`release` 传零不可见时间触发代理 40011；已改为传递并使用配置的 `invisibleDuration`，补充接线测试，并验证毒消息落 `inbox_failure` 与关闭消费者回滚不消费新消息。
- **完整记录：** 环境、命令、断言、通过结果与部署边界见 [项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md)。

### 2.8 2026-12-21 本地验收缺口补齐

- **运营令牌与 API 活测试：** 新增 `scripts/dev/oidc/temporary_human_operator_token.py`，创建临时 `platform-operator`、完成首次 TOTP 注册与 PKCE 登录并在结束后删除用户；新增 `tests/e2e/commerce_local_gaps_test.go`（标签 `e2e_local_gaps`），11 个子测试覆盖商家入驻与成员、商品审核/调价/库存、优惠券、购物车与多店结算、支付负向回调、订单取消、履约发货收货、评价与举报治理、会话完整动作、售后退款历史与秒杀运营，全部在 Kind 实跑通过。
- **运营站浏览器与经营分析：** 新增 `apps/browser-e2e/live/operations-admin.spec.ts`，通过真实运营令牌覆盖商家审批、商品审核与经营分析查询，3/3 通过；`playwright.live.config.ts` 向 Vite 服务注入 `VITE_GATEWAY_URL`，完整 live 套件 5 通过、1 跳过（未提供真实 OIDC 登录凭据）。
- **Kind 清单与库存修复：** base 从 `commerce-db` Secret 为 Trade 注入优惠券台账 URL/用户名/密码，使其与业务库共享连接及 TLS 配置；Kind overlay 将支付与退款渠道设为 `mock`、物流保持 `none`；修复新品无库存台账时 `JdbcShopInventoryReader` 因 INNER JOIN 与残留 SKU 条件导致入库 404 的缺陷，并补充 MySQL 持久化回归测试。部署清单与覆盖测试、前端类型检查通过，详细命令与边界见 [本地验收缺口补齐证据](docs/evidence/local-acceptance-gaps-2026-12-21.md)。

### 2.9 2026-12-21 前端完善与接口对齐

- **前端页面闭环：** 客户站补齐举报时间线、秒杀预约与凭证、售后详情、消息完整会话、结算地址选择与 AI 客服流式确认；运营站补齐 AI 管理端渠道/模型/套餐/客服/助手与商家消息、订单、履约、经营分析页面；路由与导航覆盖全部入口。
- **接口字段对齐：** 消息与评价增加 `createdAt` 输出，渠道管理页使用 `breaker_state`／`consecutive_fail`／`next_closed_at`，工作空间概览移除不存在的 `updated_at`，模型表单校验 `context_len` 并格式化标签；商品详情契约补充 `images` 与 `attributes`。
- **验证结果：** `pnpm -r typecheck`、`pnpm -r build` 与 `pnpm -r test` 通过（Vitest 47 条、确定性 Playwright 10 条）；Commerce Java 测试、Go 部署/混沌测试、`scripts` 68 项单测与 `make verify-platform-plans` 通过。详细记录见 [前端完善与接口字段对齐证据](docs/evidence/frontend-completion-2026-12-21.md)。
- **Kind 多副本验证：** 前端剩余缺口在 Kind 三节点、双副本实栈完成 API 与内置镜像浏览器验收（`TestFrontendRemainingGapsLive` 5/5、Playwright `test:kind` 2/2），修复媒体/消息代理、413 响应、跨副本 WebSocket 票据、秒杀运营代理/出站策略与浏览器 Origin/Host 校验，PR #12 已合并。详细记录见 [前端剩余缺口补齐证据](docs/evidence/frontend-remaining-gaps-2026-12-21.md) §9。

### 2.10 2026-12-21 剩余缺口收尾

- **跨副本消息：** 新增 `V14__messaging_realtime_events.sql` 与 Edge 共享事件中继，消息提交后各副本通过 `messaging_realtime_event` 的本地会话推送接收跨副本事件；客户站与运营站消息页增加 5 秒轮询兜底并仅在序列推进时更新已读。
- **媒体对象存储：** 新增 `S3MediaBlobStore`（path-style + AWS SigV4）、`ObjectStorageMediaRepository` 与 `V15__media_object_external_storage.sql`，默认保持 MySQL 存储，设置 `MARKET_MEDIA_STORAGE=s3` 后可切换到 MinIO/S3；配置说明见 [前端接入契约](docs/specs/frontend-backend-integration-contract.md) §8.1 与 [生产清单](deploy/kustomize/PRODUCTION.md)。
- **CI 与 OIDC 复验：** CI 新增 `web` 门禁与 R4 冻结显式步骤，并已为 `main` 启用包含六个 job 的必需检查分支保护；真实 Keycloak 授权码 + PKCE 浏览器用例在本地临时 Keycloak、当前分支 Edge 与 Kind MySQL 上 1/1 通过。详细命令与外部部署边界见 [剩余缺口收尾证据](docs/evidence/remaining-gaps-closeout-2026-12-21.md)。

### 2.11 2026-12-22 收尾后生产就绪与产品补齐

- **生产 K8s 预检与备份演练：** 新增 `scripts/verify-prod-manifest.py`（digest、18+1 工作负载副本、迁移镜像一致、mTLS、MySQL 备份与占位值检查）、对应 Python 单测与 `scripts/prod-k8s-acceptance.sh`；在隔离 `mysql:8.0.40` 实例完成 `commerce`／`market`／`ai_gateway` 逻辑备份恢复实测（备份 0.162 s、恢复 0.155 s、5,011 字节、表与关键行数一致），结果写入 `ops/observability/backup/restore-drill.md`。
- **秒杀 managed-drain 与切流回滚：** 新增 `TestManagedDrainCLIRealCohort` 与 `scripts/seckill-managed-drain-drill.sh`，用隔离 MySQL + `storetest` 策略 2 cohort 走真实 `seckillctl managed-drain`，断言 ingress 开关与未完成 outbox／票据计数变化，并验证 Compose 与 Kustomize 切流／回滚渲染；脚本实跑通过。
- **Agent 多步补偿：** 新增 `batch_add_to_cart`（1–5 件不同商品），预览绑定购物车快照与原数量并生成逐项 `operationId`；确认时逐项 checkpoint，失败时逆序恢复原数量，记录 `compensating`／`compensated`／`compensation_failed`、步骤台账与审计事件，并通过 `ActionDecisionResult.CompensationStatus` 与任务快照 `compensation_status` 回传主 Agent。
- **商品搜索与多品类运营视图：** 新增 `V16__product_category.sql` 与商品品类字段；Commerce Core／Edge 支持品类维护与运营聚合接口 `GET /api/products/operations`，Trade 目录支持 `category` 筛选与搜索；Agent 商品搜索透传 `category` 并输出品类；客户站首页、商家商品页与运营商品页补齐品类筛选、编辑与多品类运营视图。
- **验证结果：** `scripts/prod-k8s-acceptance.sh`、`scripts/seckill-managed-drain-drill.sh`、Commerce Core／Edge／Trade 相关 Java 测试、Agent Go 全量包测试与前端工作区测试／类型检查／构建通过。详细命令、实测数据与部署环境边界见 [收尾后生产就绪与产品补齐证据](docs/evidence/post-closeout-production-readiness-2026-12-22.md)。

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

浏览器前端已重建为 `apps/customer-web` 与 `apps/operations-web`，并提供 `deploy/docker/web.Dockerfile` 多阶段镜像、两站同源 `/api` 代理 nginx 配置、Compose `web` profile（18093／18094）以及 K8s Deployment／Service／NetworkPolicy；本地验证入口为 `pnpm -r test`、`pnpm -r typecheck`、`pnpm -r build` 与 `pnpm --filter @my-market/browser-e2e test`，实栈配置与结果见 [浏览器 E2E 与隔离真实栈验收](docs/evidence/e2e-acceptance-2026-12-18.md) 和 [项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md)。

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
| `tests/e2e` | 既有兼容/异步/Analytics 用例按各自环境变量或标签运行；`e2e_local_gaps` 在设置了 Edge、Trade 与 Keycloak 管理密码时执行 11 个本地缺口子测试；缺少环境变量时跳过，跳过不是端到端通过。 |
| `apps/browser-e2e` | Playwright + 系统 Chrome 驱动客户站与运营站；默认套件使用确定性 API fixture（10 条流程），`test:live` 通过 `E2E_LIVE_BUYER_TOKEN`、`E2E_LIVE_OPERATOR_TOKEN` 与 `E2E_LIVE_OIDC_USERNAME`／`E2E_LIVE_OIDC_PASSWORD` 对接真实栈（6 条流程，含真实 Keycloak 授权码 + PKCE 登录、运营审批/商品审核与经营分析）。证据见 [浏览器 E2E 与隔离真实栈验收](docs/evidence/e2e-acceptance-2026-12-18.md)、[项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md)、[本地验收缺口补齐证据](docs/evidence/local-acceptance-gaps-2026-12-21.md) 与 [前端完善与接口字段对齐证据](docs/evidence/frontend-completion-2026-12-21.md)。 |
| CI `mall` | 测试所列 Go 普通商城与公共包，不是所有秒杀／全平台测试的统称。 |
| CI `ai-gateway` | 执行 AI 域与公共 Go 测试（网关、计费、路由、Agent、Mock Provider、analytics、connectors、libs/go、pkg、tools），以及 `tools/verify` 与 `scripts` 脚本测试。 |
| CI `polyglot-build` | 构建规则、Gradle 工程解析、Java 全量测试、显式 R4 冻结门禁、计划文档门禁与图集体积检查；不是完整商城验收。 |
| CI `web` | pnpm 冻结安装、全工作区类型检查、前端单元测试、客户站/运营站生产构建与 10 条确定性 Playwright 套件。 |
| CI `deploy-contracts` | 部署 Compose/Kustomize 契约测试与 `tests/chaos/...` 观测/冻结清单校验。 |
| CI `kind-live-acceptance` | 在一次性 Kind 集群运行 `scripts/kind-live-acceptance.sh`，执行 Edge/Trade 与 Keycloak 本地实栈验收。 |
| 冻结／性能／故障记录 | 必须同时看版本、环境、命令、实际结果、跳过项和缺失项，不把历史或占位记录当成当前运行结果。 |

## 7. 文档地图

| 想了解 | 入口 |
| --- | --- |
| 项目收尾验收与部署边界 | [项目收尾验收证据](docs/evidence/project-closeout-2026-12-20.md) |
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

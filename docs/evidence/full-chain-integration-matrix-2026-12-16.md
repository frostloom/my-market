# 全链路联调矩阵与现有 E2E 执行记录

日期：2026-12-16（2026-12-21 补验）
基线：`main` @ `534dcdb4`；补验分支基于 `main` @ `c73391f6`

## 结论

本次覆盖 `tests/e2e` 中全部 11 个测试函数，并在修复两处测试准备问题后复验全部通过：

- **8 个直接通过**：`TestCommerceParity`、`TestCommerceApi`、`TestCommerceAsyncPipeline`、`TestAgentCommerceToolsDriveTrade`、`TestCommerceFactsReconcileWithMySQL`、`TestCouponFactsReconcileWithMySQL`、`TestCouponReleaseFactReconcileWithMySQL`、`TestConversationFactsReconcileWithMySQL`。
- **1 个补齐本地环境前置后通过**：`TestSeckillFactsReconcileWithMySQL` 需要启动 `mall-seckill-consumer`，并新建、warmup 秒杀活动后通过。
- **2 个修复测试夹具后通过**：
  - `TestCommerceAsyncGrantsAnAiCredit`：在测试中同步初始化 Billing tenant 后，从干净的买家 workspace 直接通过。
  - `TestGoClientUsesJavaSeckillAuthority`：按 managed allocation 契约写入 `idem_key=go-seckill:<activityId>:<allocationId>` 后通过。

主要可复用链路已验证：Java 商城下单/支付/履约/退款、AI 余额与月卡履约、Kafka → Connect → ClickHouse 事实对账、Go 秒杀权威对账、Java gRPC 秒杀权威、AI 客服商城工具预览确认。

### 2026-12-21 补验结论

- 新增 `tests/e2e/commerce_local_gaps_test.go`（标签 `e2e_local_gaps`），11 个子测试在本地 Kind 集群全部通过，覆盖商家入驻与成员、商品审核/调价/库存、优惠券、购物车与多店结算、支付负向回调、订单取消、履约发货收货、评价与举报治理、会话动作、售后退款历史与秒杀运营。
- 新增 `scripts/dev/oidc/temporary_human_operator_token.py`，为活测试创建临时 `platform-operator` 并完成首次 TOTP 注册与 PKCE 登录。
- 新增 `apps/browser-e2e/live/operations-admin.spec.ts`，覆盖商家审批、商品审核与经营分析页面，3/3 通过；完整 live 套件 5 通过、1 跳过（未提供真实 OIDC 登录凭据）。
- Kustomize base 为 Trade 接入优惠券台账，Kind overlay 选择 `mock` 支付/退款渠道并保留 `none` 物流渠道；实跑修复了新品无库存台账时 `JdbcShopInventoryReader` 入库 404 的缺陷。
- 完整命令、断言与剩余边界见 [本地验收缺口补齐证据](local-acceptance-gaps-2026-12-21.md)。

## 运行环境

- 本地 Compose 项目：`my-market-main`，使用 `deploy/compose/docker-compose.yml` 与 `deploy/compose/.env`。
- 从当前 HEAD 重建并重启了 `trade-service` 与 `commerce-edge`，使镜像包含 `940e5384` 的修复。
- `trade-service` 设置 `COMMERCE_PAYMENT_CHANNEL=mock`、`COMMERCE_REFUND_CHANNEL=mock`、`COMMERCE_SHIPPING_CHANNEL=mock`。
- 启动缺失的 `mall-seckill-consumer`，用于把 `seckill.orders` 落库到 `market.seckill_orders`。
- `analytics-facts-sink` 与 `analytics-behavior-sink` 任务均为 `RUNNING`，连接器配置包含 `commerce.messaging.facts.v1`。
- 买家令牌通过 Keycloak PKCE 临时买家获取；运营令牌通过临时服务账号获取；密钥与令牌未记录在本文档。

## 执行结果

| 用例 | 构建标签 | 结果 | 关键证据 |
|---|---|---|---|
| `TestCommerceParity` | 无 | 通过 9.59s | 4 个子测试通过：充值入账、月卡订阅、普通下单替代 Go 写路径、Go 秒杀列表；`legacyRechargeStillWorks` 按设计跳过 |
| `TestCommerceApi` | `e2e_commerce` | 通过 0.13s | 购物车 → 结算 → 支付开始 → HMAC 回调 → 订单 PAID → 售后申请 REQUESTED |
| `TestCommerceAsyncPipeline` | `e2e_commerce_async` | 通过 1.07s | 支付写入 outbox，relay 投递到 RocketMQ，履约任务达到终态且 effect 唯一 |
| `TestCommerceAsyncGrantsAnAiCredit` | `e2e_commerce_async` | 修复后通过 2.09s | 首次失败：`billing credit refused ... tenant not found: 9016`；测试补充 tenant 初始化后，新买家 workspace 的 AI_CREDIT 任务 DELIVERED，Billing topup=1 |
| `TestAgentCommerceToolsDriveTrade` | `e2e_agent_commerce` | 通过 0.05s | Preview → Confirm 加购成功，重复消费 token 被拒绝；读取订单 364（PAID）；为订单行 362 提交售后申请 16 |
| `TestCommerceFactsReconcileWithMySQL` | `e2e_analytics` | 通过 7.79s | checkout 387 对账：CheckoutConfirmed/PaymentSucceeded/FulfillmentCompleted/RefundSucceeded/ReviewSubmitted/ReviewModerated 各 1 条 |
| `TestCouponFactsReconcileWithMySQL` | `e2e_analytics` | 通过 2.14s | coupon 11 checkout 394：claim=1、redeem=1，MySQL 与 ClickHouse 一致 |
| `TestCouponReleaseFactReconcileWithMySQL` | `e2e_analytics` | 通过 2.11s | coupon 12 checkout 401：CouponReleased=1，状态 AVAILABLE |
| `TestConversationFactsReconcileWithMySQL` | `e2e_analytics` | 通过 4.14s | conversation 7：draft=1、initiated=1、messageSent=1 |
| `TestSeckillFactsReconcileWithMySQL` | 无 | 通过 3.05s | 活动 52 凭证 `M20261216065349000001`：ClickHouse 1 条事实与 MySQL 1 条 pre-order 对账一致 |
| `TestGoClientUsesJavaSeckillAuthority` | 无 | 修复后通过 0.09s | 首次失败：`seckill allocation mapping is not prepared`；按 `go-seckill:<activityId>:<allocationId>` 写入分配映射后，完整 policy2 gRPC 流程通过 |

## 环境与测试隔离发现

1. **买家身份按测试隔离**：购物车按 subject 持久化。复用同一个买家 token 连续跑多个购买类测试时，旧购物车行进入新订单，导致单行断言失败或履约套餐切换冲突。复跑方式：每个测试单独生成临时买家 token，或在购买辅助函数入口清空购物车。
2. **支付/退款/发货渠道需要显式配置**：`trade-service` 默认三个渠道均为 `none`。本地联调启动时传入 `COMMERCE_PAYMENT_CHANNEL=mock`、`COMMERCE_REFUND_CHANNEL=mock`、`COMMERCE_SHIPPING_CHANNEL=mock`。
3. **秒杀对账依赖消费者**：只启动 `mall-seckill` 时，购买会写入 Redis 并产生 Kafka 事实，但 `market.seckill_orders` 没有记录。启动 `mall-seckill-consumer` 后消费者把凭证落库，ClickHouse 与 MySQL 对账通过。
4. **AI 额度异步履约用例的准备缺口（已修复）**：`TestCommerceAsyncGrantsAnAiCredit` 的 `seedWorkspace` 只写 `commerce.ai_workspace_membership`，缺少 `ai_gateway.tenants`。已在测试中调用 `ensureParityBillingTenant(t, billingDSN, tenant)` 补齐 tenant 后再执行履约链路。
5. **BFF 与 Trade 入口地址分工**：`TestCommerceParity`、`TestSeckillFactsReconcileWithMySQL` 使用 BFF `http://127.0.0.1:18090` 作为 `MARKET_E2E_BASE_URL`；`TestCommerceApi`、异步测试、Agent 工具与 Analytics 对账使用 Trade `http://127.0.0.1:18092`。

## 修复项与复验

| 文件 | 修复 | 复验 |
|---|---|---|
| `tests/e2e/commerce_ai_fulfillment_test.go` | 在 `seedWorkspace` 后调用 `ensureParityBillingTenant`，为新建 workspace 初始化 Billing tenant | 新买家、无手动 DB 预置，`TestCommerceAsyncGrantsAnAiCredit` 通过 2.09s |
| `tests/e2e/java_seckill_authority_test.go` | allocation 按 managed 契约写入 `campaign_ref=activity:<id>` 与 `idem_key=go-seckill:<activityId>:<allocationId>`；清理按 allocation id 删除 | `TestGoClientUsesJavaSeckillAuthority` 通过 0.09s |
| 全量复跑 | 每个用例使用独立临时买家；本地栈保持 mock 渠道和 `mall-seckill-consumer` | 11/11 用例通过，见上方执行结果 |

## 全链路联调矩阵

说明：下表保留 2026-12-16 原始矩阵，并按 2026-12-21 补验结果更新状态与剩余边界；前端已重建为 `apps/customer-web` 与 `apps/operations-web`，有确定性浏览器 E2E 与真实栈 live 用例。

| 领域 | 用户旅程/场景 | 后端入口 | 现有自动化与证据 | 本次结果 | 缺口与下一步 |
|---|---|---|---|---|---|
| 身份 | 门户注册/登录 | Gateway `/auth/register`、`/auth/login` | `TestCommerceParity`；门户用户与会话 | 通过 | 门户路径保留；浏览器主登录走 Keycloak OIDC |
| 身份 | 买家 Keycloak OIDC 登录 | Keycloak realm `my-market`，client `commerce-edge` | 临时买家 PKCE 脚本；`apps/browser-e2e/live/oidc-login.spec.ts`；Java 服务验签 | 通过（真实浏览器 OIDC 用例需提供 `E2E_LIVE_OIDC_USERNAME`/`PASSWORD`） | 保持真实凭证配置 |
| 商品 | 商品目录浏览 | Trade `GET /api/catalog/products`、`/api/catalog/products/{productId}` | `TestCommerceParity`、`TestCommerceApi`、`TestAgentCommerceToolsDriveTrade`、`commerce_local_gaps_test.go` | 列表与详情通过 | V10 已落 `images`/`attributes` 并在目录列表、详情与客户站商品页展示 |
| 购物车 | 查看、加购、删除、改数量 | Trade `/api/cart`、`/api/cart/lines`、`/api/cart/lines/{skuId}` | `TestCommerceApi`、Agent 工具用例、`commerce_local_gaps_test.go` | 加购/查看/改量/删除与超库存边界通过 | 已覆盖本地 API 路径 |
| 结算 | 结算预览与确认下单 | Trade `/api/checkout/preview`、`/api/checkout`、`/api/checkout/confirm` | `TestCommerceApi`、`TestCommerceParity`、`commerce_local_gaps_test.go`；Java 单测 | 多店铺、地址快照、优惠分摊与确认幂等通过 | 已覆盖本地 API 路径 |
| 支付 | 发起支付与渠道回调 | Trade `/api/payments/checkouts/{checkoutId}/begin`、`/api/payments/callback` | `TestCommerceApi`、`TestCommerceParity`、`TestCommerceAsyncPipeline`、`TestCommerceFactsReconcileWithMySQL`、`commerce_local_gaps_test.go` | 通过（mock 渠道 + HMAC 验签，无签名/错签名/金额不符拒绝） | 真实渠道适配按部署环境接入 |
| 订单 | 订单列表、详情、取消 | Trade `/api/orders`、`/api/orders/{orderId}`、`/api/orders/{orderId}/cancel` | `TestCommerceApi`、Agent 工具用例、优惠券释放对账用例、`commerce_local_gaps_test.go` | 列表、归属、详情、取消与重放通过 | 已覆盖本地 API 路径 |
| 履约 | 支付后异步履约、发货 | Trade outbox → RocketMQ → 履约 worker；`/api/fulfillment`；商家发货接口 | `TestCommerceAsyncPipeline`、`TestCommerceAsyncGrantsAnAiCredit`、`commerce_local_gaps_test.go` | 异步/物理发货、队列、履约单元、按店铺发货与收货通过 | 已覆盖本地 API 路径 |
| 收货 | 买家确认收货 | Trade `POST /api/orders/{orderId}/lines/{lineId}/delivery` | `commerce_local_gaps_test.go`；浏览器 live 客户流程 | API 确认收货与订单状态推进通过 | 已覆盖本地 API 路径 |
| 售后 | 申请、审核、退款、历史 | Trade `/api/orders/lines/{lineId}/after-sales`、`/api/after-sales/{requestId}/decision`、`/api/after-sales/{requestId}/refund`、`/api/me/after-sales`、`/api/shops/{shopId}/after-sales`、`/api/after-sales/queue` | `TestCommerceParity`、`TestCommerceFactsReconcileWithMySQL`、Agent 工具用例、`commerce_local_gaps_test.go` | 申请、权限边界、驳回/通过、运营队列、历史与 mock 退款通过 | 退款补券需先落冻结规则快照再接入 Trade 退款流程 |
| 营销 | 优惠券领取、核销、释放 | Trade `/api/me/coupons`、`/api/me/coupons/{templateId}/claim`、`/api/coupons`、结算锁券/释放 | `TestCouponFactsReconcileWithMySQL`、`TestCouponReleaseFactReconcileWithMySQL`、`commerce_local_gaps_test.go` | 模板、领取、预算耗尽、锁定/释放/核销、过期与停发通过 | 退款补券保留 Core 台账能力与单测，Trade 接线按冻结规则快照推进 |
| 评价 | 提交、审核、回复、删除、店铺评价 | Trade `/api/orders/{orderId}/lines/{lineId}/reviews`、`/api/reviews/{reviewId}/moderation`、`/api/reviews/{reviewId}/reply`、`/api/me/reviews`、`/api/shops/{shopId}/reviews*`、`/api/reviews/queue` | `TestCommerceFactsReconcileWithMySQL`、`commerce_local_gaps_test.go` | 提交、审核通过/驳回、公开列表、回复与删除通过 | 已覆盖本地 API 路径 |
| 消息 | 会话创建、开启、消息、阻断、关闭、已读 | Edge `/api/conversations*`；Behavior Collector `commerce.messaging.behavior.v1` | `TestConversationFactsReconcileWithMySQL`、`commerce_local_gaps_test.go` | 创建、开启、发送、幂等重放、历史、已读、阻断/解阻、关闭与归属边界通过 | 已覆盖本地 API 路径 |
| 商家 | 入驻申请、平台审核、我的店铺、成员管理 | Edge `/api/merchants/applications*`、`/api/me/shops`、`/api/shops/{shopId}/members*` | `commerce_local_gaps_test.go`；`apps/browser-e2e/live/operations-admin.spec.ts`；Edge 单测 | API 与运营浏览器审批通过 | 已覆盖本地链路 |
| 商家 | 商品创建、提交、审核、调价、列表 | Edge `/api/products*`；Trade 库存/概览接口 | `commerce_local_gaps_test.go`、`operations-admin.spec.ts`、浏览器 live 运营流程 | 草稿、审核、调价、入库幂等与店铺库存/概览通过 | 已覆盖本地链路 |
| 商家 | 商家订单、发货、售后历史 | Trade `/api/shops/{shopId}/orders*`、`/api/shops/{shopId}/orders/{orderId}/lines/{lineId}/ship`、`/api/shops/{shopId}/after-sales*` | `commerce_local_gaps_test.go` | 店铺订单、按店铺发货与售后历史通过 | 已覆盖本地 API 路径 |
| 运营 | 商品审核、商家审核 | Edge `/api/products/{productId}/review`、`/api/merchants/applications/{applicationId}/approve`、`/api/merchants/applications/{applicationId}/reject` | `commerce_local_gaps_test.go`、`operations-admin.spec.ts`、`temporary_human_operator_token.py` | 临时 TOTP 运营账号下 API 与浏览器审批通过 | 正式账号由部署环境 `provision-operator.sh` 开通 |
| 运营 | 评价审核 | Trade `/api/reviews/{reviewId}/moderation` | `TestCommerceFactsReconcileWithMySQL`、`commerce_local_gaps_test.go` | 通过/驳回与公开结果通过 | 已覆盖本地 API 路径 |
| 运营 | 售后仲裁、退款队列 | Trade `/api/after-sales/{requestId}/decision`、`/api/after-sales/{requestId}/refund`、`/api/after-sales/queue` | `TestCommerceParity`、`TestCommerceFactsReconcileWithMySQL`、`commerce_local_gaps_test.go` | 队列读取、权限边界、仲裁与 mock 退款通过 | 真实退款渠道按部署环境接入 |
| 运营 | 举报治理 | Edge `/api/reports*` | `commerce_local_gaps_test.go`；Edge 单测 | 提交、队列、证据领取、驳回、申诉、关闭与时间线通过 | 已覆盖本地 API 路径 |
| 运营 | 秒杀活动运营、异常、关闭 | Trade `/api/seckill/campaigns*`、`/api/seckill/reservations`、`/api/seckill/poison`；Go seckill 管理命令 | `TestSeckillFactsReconcileWithMySQL`、`TestGoClientUsesJavaSeckillAuthority`、`commerce_local_gaps_test.go` | 运营权限、活动、预约/毒消息读取、未知关闭与买家 403 通过 | 真实活动 cohort 的 `managed-drain` 计数在目标环境记录 |
| 分析 | 指标查询 API | `analytics/query-api`；Gateway `/api/analytics/*`；运营 `/ops/analytics` | Query API golden tests、隔离全栈、`operations-admin.spec.ts`、Kind 分析实跑 | 指标目录、样本查询与运营浏览器查询页面通过 | 目标环境接入监控与 SLO |
| 分析 | 订单/支付/履约/退款/评价/优惠券/会话/秒杀事实对账 | Kafka → Connect → ClickHouse `raw_fact` / `raw_seckill` | 多个 `e2e_analytics` 用例、`TestSeckillFactsReconcileWithMySQL`、Kind Connect→ClickHouse 实跑 | 通过 | 负载下对账与查询压测按目标环境验收 |
| AI | AI 客服商城工具（预览→确认加购/售后） | Agent 工具层 `/portal/chat`、`X-Buyer-Authorization`、`ConfirmationToken` | `TestAgentCommerceToolsDriveTrade`；确定性 LLM 对话循环证据 | 工具层通过 | 接入真实模型提供方时补对话回归；多步写工具接入时补补偿钩子 |
| AI | AI 余额充值、月卡订阅、AI 履约 | Trade → Billing gRPC；Gateway/Billing `/portal/*` | `TestCommerceParity`（充值、月卡）；`TestCommerceAsyncGrantsAnAiCredit` | 通过 | AI 网关/模型调用链路按部署环境回归 |
| 前端 | Customer Web / Operations Web / 管理台页面与浏览器 E2E | `apps/customer-web`、`apps/operations-web`、`apps/browser-e2e` | 确定性 Playwright 6 条；live 套件 5 通过 1 跳过（含客户购买、商家库存/概览、运营审批/商品审核/经营分析）；Kind 站点与 nginx 代理实跑 | 通过 | 真实 OIDC 登录用例按需提供临时凭证执行 |
| 部署 | K8s/Kind、mTLS、多节点与性能验收 | `deploy/kustomize`、`deploy/compose`、证据文档 | Kind 三节点实跑、清单测试、`e2e_local_gaps` 与浏览器 live 实跑 | local Kind 清单与链路通过 | 生产集群不可变 digest、托管数据组件、持久卷、备份与 SLO 告警按目标环境验收 |

## 优先处理项

1. **固定本地联调前置脚本**：在联调 runbook 中显式列出 mock 渠道、`mall-seckill-consumer`、analytics connector 初始化与每测试独立买家 token，避免环境状态导致假失败。
2. **补齐后端接口级 E2E**：按矩阵未覆盖项优先补商品详情/规格、商家与运营全流程、售后退款历史、评价回复删除、会话完整动作、履约队列/收货、query-api。
3. **进入下一步前端与 AI 客服改造**：先做最小前端骨架和 AI 客服结构化对话页，再扩展全页面。

## 本次运行命令模板

以下为可复现的命令形态，敏感值通过本地环境文件注入：

```bash
# 基础环境（示例，不含真实密钥）
export MARKET_E2E_BASE_URL=http://127.0.0.1:18090   # parity / seckill facts 使用 BFF
export MARKET_E2E_JAVA_BASE_URL=http://127.0.0.1:18092
export MARKET_E2E_EDGE_BASE_URL=http://127.0.0.1:18091
export MARKET_E2E_TRADE_URL=http://127.0.0.1:18092
export MARKET_E2E_GATEWAY_URL=http://127.0.0.1:18080
export MARKET_E2E_BEHAVIOR_COLLECTOR_URL=http://127.0.0.1:18110
export MARKET_E2E_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/commerce?parseTime=true'
export MARKET_E2E_BILLING_MYSQL_DSN='root:...@tcp(127.0.0.1:3307)/ai_gateway?parseTime=true'
export MARKET_E2E_CALLBACK_SECRET='<from deploy/compose/.env>'
export MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD='<from deploy/compose/.env>'
export CLICKHOUSE_URL=http://127.0.0.1:28123
export CLICKHOUSE_USER=analytics
export CLICKHOUSE_PASSWORD='<from deploy/compose/.env>'

# 每个用例使用独立临时买家 token；Commerce API/异步/Agent/Analytics 对账使用 Trade 18092 作为 MARKET_E2E_BASE_URL
go test ./tests/e2e -run '^TestCommerceParity$' -count=1 -v
MARKET_E2E_BASE_URL=http://127.0.0.1:18092 go test -tags e2e_commerce ./tests/e2e -run '^TestCommerceApi$' -count=1 -v
MARKET_E2E_BASE_URL=http://127.0.0.1:18092 go test -tags e2e_commerce_async ./tests/e2e -run 'TestCommerceAsyncPipeline|TestCommerceAsyncGrantsAnAiCredit' -count=1 -v
MARKET_E2E_BASE_URL=http://127.0.0.1:18092 go test -tags e2e_agent_commerce ./tests/e2e -run '^TestAgentCommerceToolsDriveTrade$' -count=1 -v
MARKET_E2E_BASE_URL=http://127.0.0.1:18092 go test -tags e2e_analytics ./tests/e2e -run '^(TestCommerceFactsReconcileWithMySQL|TestCouponFactsReconcileWithMySQL|TestCouponReleaseFactReconcileWithMySQL|TestConversationFactsReconcileWithMySQL)$' -count=1 -v
```

`TestSeckillFactsReconcileWithMySQL` 需要额外的 `MARKET_E2E_COOKIE`、`MARKET_E2E_ACTIVITY_ID` 与指向 `market` 库的 `MARKET_E2E_MYSQL_DSN`；`TestGoClientUsesJavaSeckillAuthority` 需要 `MARKET_E2E_TRADE_GRPC_ADDR`、`MARKET_E2E_TRADE_CONTROL_TOKEN` 与 `MARKET_MYSQL_DSN`。

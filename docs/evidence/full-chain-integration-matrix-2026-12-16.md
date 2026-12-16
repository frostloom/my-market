# 全链路联调矩阵与现有 E2E 执行记录

日期：2026-12-16
基线：`main` @ `534dcdb4`

## 结论

本次覆盖 `tests/e2e` 中全部 11 个测试函数，并在修复两处测试准备问题后复验全部通过：

- **8 个直接通过**：`TestCommerceParity`、`TestCommerceApi`、`TestCommerceAsyncPipeline`、`TestAgentCommerceToolsDriveTrade`、`TestCommerceFactsReconcileWithMySQL`、`TestCouponFactsReconcileWithMySQL`、`TestCouponReleaseFactReconcileWithMySQL`、`TestConversationFactsReconcileWithMySQL`。
- **1 个补齐本地环境前置后通过**：`TestSeckillFactsReconcileWithMySQL` 需要启动 `mall-seckill-consumer`，并新建、warmup 秒杀活动后通过。
- **2 个修复测试夹具后通过**：
  - `TestCommerceAsyncGrantsAnAiCredit`：在测试中同步初始化 Billing tenant 后，从干净的买家 workspace 直接通过。
  - `TestGoClientUsesJavaSeckillAuthority`：按 managed allocation 契约写入 `idem_key=go-seckill:<activityId>:<allocationId>` 后通过。

主要可复用链路已验证：Java 商城下单/支付/履约/退款、AI 余额与月卡履约、Kafka → Connect → ClickHouse 事实对账、Go 秒杀权威对账、Java gRPC 秒杀权威、AI 客服商城工具预览确认。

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

说明：前端应用已由 `cb710efa` 删除，当前仅有 `docs/design-v2` 静态设计稿；下表“前端”一列统一为待重建。

| 领域 | 用户旅程/场景 | 后端入口 | 现有自动化与证据 | 本次结果 | 缺口与下一步 |
|---|---|---|---|---|---|
| 身份 | 门户注册/登录 | Gateway `/auth/register`、`/auth/login` | `TestCommerceParity`；门户用户与会话 | 通过 | 恢复前端登录页并对接 |
| 身份 | 买家 Keycloak OIDC 登录 | Keycloak realm `my-market`，client `commerce-edge` | 临时买家 PKCE 脚本；Java 服务验签 | 通过 | 前端接入 PKCE 流程 |
| 商品 | 商品目录浏览 | Trade `GET /api/catalog/products` | `TestCommerceParity`、`TestCommerceApi`、`TestAgentCommerceToolsDriveTrade` | 通过 | 目录只返回 `productId/skuId/shopId/name/priceCents`；补商品详情、规格 `spec`、图片与属性接口，供详情页和 AI 推荐使用 |
| 购物车 | 查看、加购、删除、改数量 | Trade `/api/cart`、`/api/cart/lines`、`/api/cart/lines/{skuId}` | `TestCommerceApi`、Agent 工具用例、`TestCommerceParity` | 加购/查看/删除通过 | 补修改数量与库存边界 live E2E |
| 结算 | 结算预览与确认下单 | Trade `/api/checkout/preview`、`/api/checkout`、`/api/checkout/confirm` | `TestCommerceApi`、`TestCommerceParity`；Java 单测 | 确认下单通过 | 补多商家、优惠分摊、确认幂等 live E2E |
| 支付 | 发起支付与渠道回调 | Trade `/api/payments/checkouts/{checkoutId}/begin`、`/api/payments/callback` | `TestCommerceApi`、`TestCommerceParity`、`TestCommerceAsyncPipeline`、`TestCommerceFactsReconcileWithMySQL` | 通过（mock 渠道 + HMAC 验签） | 补无签名/错签名/金额不符的 live 负向回归；真实渠道适配另列 |
| 订单 | 订单列表、详情、取消 | Trade `/api/orders`、`/api/orders/{orderId}`、`/api/orders/{orderId}/cancel` | `TestCommerceApi`、Agent 工具用例、优惠券释放对账用例 | 详情/取消相关链路通过 | 补买家订单列表分页与取消专项 E2E |
| 履约 | 支付后异步履约、发货 | Trade outbox → RocketMQ → 履约 worker；`COMMERCE_SHIPPING_CHANNEL=mock` | `TestCommerceAsyncPipeline`、`TestCommerceAsyncGrantsAnAiCredit`、`compose-full-chain-e2e-2026-12-15.md` | 普通异步/物理发货与 AI credit 均通过 | 补履约队列、重试、商家发货接口 E2E |
| 收货 | 买家确认收货 | Trade `POST /api/orders/{orderId}/lines/{lineId}/delivery` | Java 单测/证据文档 | 未在本次 E2E 覆盖 | 补 API 级 E2E 与前端页面 |
| 售后 | 申请、审核、退款、历史 | Trade `/api/orders/lines/{lineId}/after-sales`、`/api/after-sales/{requestId}/decision|refund`、`/api/me/after-sales`、`/api/shops/{shopId}/after-sales`、`/api/after-sales/queue` | `TestCommerceParity`、`TestCommerceFactsReconcileWithMySQL`、Agent 工具用例；历史路由有 Java 持久化测试 | 申请/审核/退款通过（mock 退款） | 为历史列表/详情与售后队列补 live E2E |
| 营销 | 优惠券领取、核销、释放 | Trade `/api/me/coupons`、`/api/me/coupons/{templateId}/claim`，结算锁券/释放 | `TestCouponFactsReconcileWithMySQL`、`TestCouponReleaseFactReconcileWithMySQL` | 通过 | 补券过期、预算耗尽、退款补券 E2E |
| 评价 | 提交、审核、回复、删除、店铺评价 | Trade `/api/orders/{orderId}/lines/{lineId}/reviews`、`/api/reviews/{reviewId}/moderation|reply`、`/api/me/reviews`、`/api/shops/{shopId}/reviews*`、`/api/reviews/queue` | `TestCommerceFactsReconcileWithMySQL` 覆盖提交与审核；其余为 Java 测试 | 提交/审核通过 | 补回复、删除、商家评价列表、审核队列 live E2E |
| 消息 | 会话创建、开启、消息、阻断、关闭、已读 | Edge `/api/conversations*`；Behavior Collector `commerce.messaging.behavior.v1` | `TestConversationFactsReconcileWithMySQL` 覆盖创建/开启/元数据消息 | 部分通过 | 补其余消息动作 live E2E 与前端会话页 |
| 商家 | 入驻申请、平台审核、我的店铺、成员管理 | Edge `/api/merchants/applications*`、`/api/me/shops`、`/api/shops/{shopId}/members*` | Edge 单测；原 Browser E2E 已随前端删除 | 未在本次 E2E 覆盖 | 补 API 级商家-运营串联 E2E |
| 商家 | 商品创建、提交、审核、调价、列表 | Edge `/api/products*` | Edge/Java 单测 | 未在本次 E2E 覆盖 | 补完整商品生命周期 E2E |
| 商家 | 商家订单、发货、售后历史 | Trade `/api/shops/{shopId}/orders*`、`/api/shops/{shopId}/orders/{orderId}/lines/{lineId}/ship`、`/api/shops/{shopId}/after-sales*` | Java 单测与持久化测试 | 未在本次 E2E 覆盖 | 补商家角色 E2E |
| 运营 | 商品审核、商家审核 | Edge `/api/products/{productId}/review`、`/api/merchants/applications/{applicationId}/approve|reject` | Edge 单测；原 Browser E2E 已删除 | 未在本次 E2E 覆盖 | 用临时 operator token 补 live E2E |
| 运营 | 评价审核 | Trade `/api/reviews/{reviewId}/moderation` | `TestCommerceFactsReconcileWithMySQL`（operator token） | 通过 | 保持现有用例并覆盖驳回/隐藏 |
| 运营 | 售后仲裁、退款队列 | Trade `/api/after-sales/{requestId}/decision|refund`、`/api/after-sales/queue` | `TestCommerceParity`、`TestCommerceFactsReconcileWithMySQL` | 仲裁/退款通过 | 补队列读取与权限边界 E2E |
| 运营 | 举报治理 | Edge `/api/reports*` | Edge 单测 | 未在本次 E2E 覆盖 | 补 API 级 E2E |
| 运营 | 秒杀活动运营、异常、关闭 | Trade `/api/seckill/campaigns*`、`/api/seckill/poison`；Go seckill 管理命令 | `TestSeckillFactsReconcileWithMySQL`（购买对账）、`TestGoClientUsesJavaSeckillAuthority`；managed seckill 证据 | 购买对账与 Java gRPC 权威通过 | 补运营接口 live E2E |
| 分析 | 指标查询 API | `analytics/query-api` | golden tests；本次未启动 query-api | 未在本次运行 | 启动 query-api 并补 live E2E |
| 分析 | 订单/支付/履约/退款/评价/优惠券/会话/秒杀事实对账 | Kafka → Connect → ClickHouse `raw_fact` / `raw_seckill` | 多个 `e2e_analytics` 用例、`TestSeckillFactsReconcileWithMySQL` | 通过 | 补负载下对账与查询 API 端到端 |
| AI | AI 客服商城工具（预览→确认加购/售后） | Agent 工具层 `/portal/chat`、`X-Buyer-Authorization`、`ConfirmationToken` | `TestAgentCommerceToolsDriveTrade`；`compose-full-chain-e2e-2026-12-15.md` 的确定性 LLM 对话循环 | 工具层通过 | 补 `/portal/chat` 自动化 E2E；按需求补商品推荐、结构化确认卡与商城 FAQ 知识库 |
| AI | AI 余额充值、月卡订阅、AI 履约 | Trade → Billing gRPC；Gateway/Billing `/portal/*` | `TestCommerceParity`（充值、月卡）；`TestCommerceAsyncGrantsAnAiCredit` | 通过 | 补 AI 网关/模型调用链路回归 |
| 前端 | Customer Web / Operations Web / 管理台页面与浏览器 E2E | 原 `apps/*` 已删除 | 目前仅有 `docs/design-v2` 静态稿 | 不存在 | 按 `docs/design-v2` 重建 workspace 与最小购买骨架；恢复浏览器 E2E |
| 部署 | K8s/Kind、mTLS、多节点与性能验收 | `deploy/kustomize`、证据文档 | 既有 evidence 文档 | 本次未重跑 | 在前端与主链路补齐后执行完整验收 |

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

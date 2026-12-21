# 本地验收缺口补齐证据（2026-12-21）

基线：`main` @ `c73391f6`，工作分支 `feat/local-acceptance-gaps`。本轮在本地 Kind 集群 `my-market-ha` / 命名空间 `my-market-smoke` 补齐全链路矩阵中可本地落地的接口、浏览器、运维令牌与部署清单缺口，并修复实跑暴露的库存入库缺陷。验证限定在本地 Kind、临时端口转发与临时 Keycloak 用户；密钥、令牌与临时用户均未写入仓库。

## 1. 临时人类运营令牌脚本

新增 `scripts/dev/oidc/temporary_human_operator_token.py`：

- 通过 Keycloak Admin API 创建临时用户并授予 `platform-operator`。
- 按 PKCE 授权码流程登录，读取首次登录的 TOTP 注册表单，使用隐藏 `totpSecret` 的原始 ASCII 密钥按 HMAC-SHA256、30 秒步长生成 6 位验证码完成 `CONFIGURE_TOTP`。
- 换取访问令牌后先删除临时用户，再仅向标准输出打印 JWT；删除失败时脚本以非零状态退出且不输出令牌。
- 环境变量沿用临时买家脚本：`E2E_ADMIN_PASSWORD`、`E2E_KEYCLOAK_URL`、`E2E_REALM`、`E2E_ADMIN_USER`、`E2E_ISSUER`、`E2E_CLIENT_ID`、`E2E_REDIRECT`。

该脚本供 `e2e_local_gaps` 套件与运营浏览器实测直接调用；部署环境正式运营账号继续由 `scripts/dev/provision-operator.sh` 开通。

## 2. 全链路缺口 API 活测试

新增 `tests/e2e/commerce_local_gaps_test.go`（构建标签 `e2e_local_gaps`），入口 `TestLocalAcceptanceGapsLive`，顺序覆盖 11 个子测试：

| 子测试 | 覆盖内容 |
|---|---|
| `merchantOnboardingAndMembership` | 商家入驻申请、运营审批与驳回、`/api/me/shops`、成员授权/撤销与 STAFF 权限边界 |
| `catalogDraftReviewPriceAndInventory` | 商品草稿、提交审核、运营审核队列与通过、调价、库存入库幂等与流水 |
| `couponsTemplatesBudgetAndClaim` | 优惠券模板创建、领取、预算耗尽、展示标记、台账、过期与停发 |
| `cartCheckoutPaymentAndNegativeCallbacks` | 购物车加购/改量/删除、超卖确认失败且库存不变、多店铺预览与地址快照、优惠分摊断言（行分摊/商家订单合计/应付对账）、确认幂等、mock 支付、无签名/错签名/金额不符回调拒绝与 mock 完成 |
| `orderCancelReleasesCouponAndStock` | 订单列表、归属校验、取消、取消重放、优惠券锁定/释放/核销 |
| `fulfillmentShippingDeliveryAndShopOrders` | 履约队列、履约单元、商家按店铺发货、买家确认收货、店铺订单列表 |
| `reviewsModerationReplyDeleteAndReports` | 评价提交、审核通过/驳回、公开列表、回复、删除；举报提交、队列、证据领取、驳回、申诉、关闭与时间线；消息举报动作与关闭 |
| `conversationLifecycleAndMessageReport` | 会话创建、开启、发送、幂等重放、`after` 历史、已读、阻断、阻断拒绝、仅阻断者解阻、关闭、列表与陌生人 403 |
| `afterSaleDecisionRefundAndHistory` | 售后申请、历史、STAFF 403、商家驳回、商家通过、运营队列与退款执行、重放 |
| `couponExpiryStopAndSeckillOperations` | 优惠券过期与停发；秒杀运营活动与毒消息读取、预约接口读取（无活动时读空列表），运营查询预约时买家 403，未知活动关闭 404 |
| `revokeShopMemberAtEnd` | 收尾撤销测试店铺成员 |

运行结果：

```text
go test -tags e2e_local_gaps ./tests/e2e -run '^TestLocalAcceptanceGapsLive$' -count=1 -v
--- PASS: TestLocalAcceptanceGapsLive
11/11 subtests PASS
```

运行前置：

- Kind 端口转发：Edge `38091 -> 8080`、Trade `38092 -> 8080`、Keycloak `38081 -> 8080`。
- `trade-service` 所在 `commerce-config` 选择 `COMMERCE_PAYMENT_CHANNEL=mock`、`COMMERCE_REFUND_CHANNEL=mock`；`shipping` 保持 `none`，验证商家手工发货路径。
- Edge/Trade 提供测试买家令牌；`MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD` 用于脚本临时创建买家和 TOTP 运营账号；设置 `MARKET_E2E_CALLBACK_SECRET` 时同时执行金额不符签名回调断言。

命令示例（密钥从临时环境注入，不写入仓库）：

```bash
MARKET_E2E_EDGE_URL=http://127.0.0.1:38091 \
MARKET_E2E_TRADE_URL=http://127.0.0.1:38092 \
MARKET_E2E_KEYCLOAK_URL=http://127.0.0.1:38081 \
MARKET_E2E_OIDC_ISSUER=http://127.0.0.1:38081/realms/my-market \
MARKET_E2E_KEYCLOAK_ADMIN_PASSWORD='<临时管理员密码>' \
MARKET_E2E_CALLBACK_SECRET='<本地回调密钥>' \
go test -tags e2e_local_gaps ./tests/e2e -run '^TestLocalAcceptanceGapsLive$' -count=1 -v
```

## 3. 运营站浏览器活测试

- 新增 `apps/browser-e2e/live/operations-admin.spec.ts`，连接真实 Edge、Trade、Gateway：
  1. 运营通过 `on-behalf` 审批待审商家申请，并在 `/ops/applications` 看到 `已通过申请 #id`。
  2. 运营准备店铺后，买家用真实令牌创建并提交商品，运营在 `/ops/products` 审核通过并看到 `PUBLISHED` 结果。
  3. 运营在 `/ops/analytics` 加载 `经营分析`，核对 `样本量口径`、数据质量徽标、执行查询并看到 `数据质量 / 样本量` 与 `时间窗口`。
- `apps/browser-e2e/playwright.live.config.ts` 向两个 Vite 服务注入 `VITE_GATEWAY_URL`；`apps/browser-e2e/live/support.ts` 的 `signInWithToken` 支持传入角色，默认 `['customer','merchant-owner']`。
- 运行结果：`operations-admin.spec.ts` 3/3 通过；完整 `test:live` 5 通过、1 跳过，跳过项为未提供 `E2E_LIVE_OIDC_USERNAME` / `E2E_LIVE_OIDC_PASSWORD` 的真实 OIDC 登录用例。
- `pnpm --dir apps/browser-e2e typecheck` 通过。

命令示例：

```bash
E2E_LIVE_BUYER_TOKEN='<临时买家令牌>' \
E2E_LIVE_OPERATOR_TOKEN='<临时 TOTP 运营令牌>' \
E2E_LIVE_EDGE_URL=http://127.0.0.1:38091 \
E2E_LIVE_TRADE_URL=http://127.0.0.1:38092 \
E2E_LIVE_GATEWAY_URL=http://127.0.0.1:38080 \
E2E_LIVE_OIDC_ISSUER=http://127.0.0.1:38081/realms/my-market \
pnpm --filter @my-market/browser-e2e test:live
```

## 4. Kustomize 本地渠道与优惠券台账接线

- `deploy/kustomize/base/deployment-trade.yaml` 从 `commerce-db` Secret 的 `url`、`username`、`password` 注入 `COMMERCE_COUPONS_LEDGER_URL`、`COMMERCE_COUPONS_LEDGER_USERNAME`、`COMMERCE_COUPONS_LEDGER_PASSWORD`，使台账与业务库使用同一连接串、账号及 TLS 配置；ConfigMap 不保存硬编码数据库地址或账号。
- 缺少台账连接配置时 Trade 不装配优惠券、评价、履约与秒杀运营控制器，Secret 补齐后这些接口可用。
- `deploy/kustomize/overlays/kind/kustomization.yaml` 增加唯一变量 patch，将 `COMMERCE_PAYMENT_CHANNEL` 与 `COMMERCE_REFUND_CHANNEL` 设为 `mock`，物流渠道保持 `none` 以覆盖商家手工发货；生产与其他 overlay 保持 base 的 `none` 默认值。
- `deploy/kustomize/base/smoke_overlay_test.go` 新增两项测试：`TestKindOverlaySelectsLocalPaymentAndRefundChannels`、`TestTradeServiceReceivesCouponLedgerConfiguration`。
- 验证结果：`go test ./deploy/kustomize/... ./deploy/compose` 全部通过。

## 5. Kind 实跑暴露并修复的库存缺陷

新发布商品尚无 `inventory_ledger` 行时，库存入库请求返回 `404 sku N does not belong to shop M`。根因是 `JdbcShopInventoryReader` 曾用 `INNER JOIN inventory_ledger`，改为 `LEFT JOIN` 后 SKU 查询仍残留 `l.sku_id = ?` 条件，将无台账商品过滤为空。

修复 `services/commerce/trade-service/src/main/java/com/frostloom/market/trade/inventory/JdbcShopInventoryReader.java`：

- 以 `commerce.product p LEFT JOIN inventory_ledger l ON l.sku_id = p.id` 读取库存，缺失台账按 `COALESCE` 返回 0。
- 店铺库存查询按 `p.shop_id` 过滤并按 `p.id` 排序；SKU 库存查询按 `p.shop_id` 与 `p.id` 过滤。
- 修复后 `catalogDraftReviewPriceAndInventory` 的首次入库与幂等流水断言通过；新增 `JdbcShopInventoryReaderTest` 在真实 MySQL 上固定“商品无台账行时可见为零库存并接受首次入库”的回归。

## 6. 验证结果与剩余边界

- `./gradlew :services:commerce:commerce-core:test :services:commerce:edge:test :services:commerce:trade-service:test`：`BUILD SUCCESSFUL in 4m 59s`（Commerce Core 与 Trade 测试执行，Edge 测试产物为 UP-TO-DATE）。
- `./gradlew :services:commerce:trade-service:test --tests com.frostloom.market.trade.inventory.JdbcShopInventoryReaderTest --offline`：通过。
- `go test ./deploy/kustomize/... ./deploy/compose`：通过。
- `go vet -tags e2e_local_gaps ./tests/e2e` 与 `go test -tags e2e_local_gaps ./tests/e2e -run '^$'`：通过。
- `make verify-platform-plans`：151 项测试通过，26 份文档校验通过。
- `pnpm --dir apps/browser-e2e typecheck`：通过。
- 审核修复后复验：`JdbcShopInventoryReaderTest` 通过；将 Kind `commerce-config` 台账改为读取 `commerce-db` Secret 并滚动重启 Trade 后，`TestLocalAcceptanceGapsLive` 11/11 子测试通过（含分摊对账断言、预约接口读取与过期轮询），并验证修正后的 `MARKET_E2E_OIDC_ISSUER` 命令可在宿主执行。
- Kind API 与浏览器实跑结果见第 2、3 节。
- 仍需目标环境或后续规格承接的边界：
  - 真实支付、物流、退款服务商端点与凭据接入；Kind 仅验证 `mock` 支付/退款与手工发货。
  - 正式运营账号开通、首次改密与 TOTP 注册由部署环境通过 `provision-operator.sh` 执行；本轮脚本只创建并清理临时测试账号。
  - 退款补券冻结规则快照与 Trade 售后接线已在后续分支补齐，见 [剩余生产就绪项补齐证据](remaining-production-readiness-2026-12-21.md) 第 1 节。
  - 秒杀真实活动 cohort 的 `managed-drain` 计数与切流需在目标环境按 runbook 记录。
  - 生产 K8s 的不可变镜像 digest、托管数据组件、持久卷、定时备份、Prometheus/Grafana/Langfuse 与 SLO 告警按目标集群验收；仓库已补生产清单、备份组件、订单 Worker 组件与 ClickHouse 升级 Runbook，见 [剩余生产就绪项补齐证据](remaining-production-readiness-2026-12-21.md) 第 4 节。

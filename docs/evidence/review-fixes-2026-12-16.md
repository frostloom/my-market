# 评审问题修复与本地全链路复验：2026-12-16

本次处理 2026-12-15 评审列出的问题，并在本地 Compose 分析栈上复验新增分析事实的真实
Kafka → Connect → ClickHouse 链路。

## 修复项

| 项目 | 改动 | 验证 |
|---|---|---|
| 压测唯一 ID 与计划数竞态 | `tools/commerce-loadtest` 使用原子自增返回的 ID，报告 `Planned` 取实际签发数，按请求数或截止时间停止签发 | `go test -race -count=20 ./tools/commerce-loadtest` 通过 |
| 平台计划校验覆盖新增分析事件 | `tools/verify/platform_plan_docs.py` 补充 `CouponReleased`、`ReviewModerated`、`ConversationMessageSent` 的角色与多命令/多状态转移规则，并反向校验目录事件必须出现在评审角色表 | 151 个校验器测试通过；`make verify-platform-plans` 校验 26 份文档通过 |
| Trade 读取商品名不跨表 JOIN | 新增 Core 只读接口 `ProductNameReader` 与实现 `JdbcProductNameReader`；`JdbcAfterSaleHistory`、`JdbcAfterSaleQueue`、`JdbcOrderReader`、`JdbcShopOrderReader` 先读 Trade 自己的行，再按商品 ID 批量向 Core 读取名称 | Java commerce 三模块测试通过 |
| Edge 构造 Outbox 适配器归位 | Core 新增 `AnalyticsOutboxConfiguration` 提供 `AnalyticsFactOutbox` Bean；Edge `MessagingConfiguration` 通过 `@Import` 注入，不再在 Edge 直接 `new JdbcAnalyticsFactOutbox` | `ConversationHttpTest` 与 Edge 测试通过 |
| 条件更新后重载与写事实重复 | Core 新增 `ConditionalUpdate.record`，`JdbcCouponStore.redeem/release`、`JdbcReviewStore.moveStatus`、`JdbcMessagingStore.open` 共用条件更新、命中后写事实的事务形状，0 行更新不产生副作用 | `AnalyticsOutboxPersistenceTest` 等 MySQL 持久化测试通过 |
| RocketMQ 初始化重试重复 | `scripts/rocketmq-local-init.sh` 提取 `retry_admin`，topic 与订阅组各自重试 60 次 | `bash -n` 语法检查通过 |
| 售后历史响应重复类型 | `AfterSaleHistoryController` 直接返回 `AfterSaleHistory.Entry`，删除重复的 `EntryView` 映射，JSON 形状保持一致 | trade-service 测试通过 |
| mTLS 注释与实现一致 | `libs/go/mtls/mtls.go` 注释说明 `ServerConfig` 拒绝空 `allowedClients` 与其他服务证书 | `go test ./libs/go/mtls/...` 通过 |
| 连接器幂等更新请求体 | `deploy/compose/docker-compose.yml` 的 `analytics-connect-init` 在连接器已存在时先提取 `config` 对象再调用 `PUT /connectors/{name}/config`；新增 `TestConnectorInitUpdatesExistingConnectorWithConfigObject` 固定该行为 | `go test ./deploy/compose` 通过；本地重跑 `analytics-connect-init` 退出码 0，两个连接器配置更新成功 |

## 新增真实对账测试

`tests/e2e/analytics_new_facts_reconcile_test.go`（`-tags e2e_analytics`）新增两条测试，
并在 `TestCommerceFactsReconcileWithMySQL` 中加入评价审核：

- `TestCouponReleaseFactReconcileWithMySQL`：领券、带券结账、取消未支付订单并触发
  `CouponReleased`，核对 MySQL 中 `coupon_instance.status = AVAILABLE` 与 ClickHouse
  `analytics.raw_fact` 中的 `released_status`、唯一 `event_id`。
- `TestConversationFactsReconcileWithMySQL`：经 Edge 创建并开启会话，核对 MySQL
  `conversation` 状态 `ACTIVE` 与 `raw_fact` 中的 `ConversationDraftCreated`、
  `ConversationInitiated`；再经 behavior-collector 提交 `ConversationMessageSent`
  元数据事件，核对 `raw_behavior` 中的 `conversation_id`。
- `TestCommerceFactsReconcileWithMySQL`：提交评价后以平台运营 token 执行 `PUBLISH`，
  核对 MySQL `review.status/version` 与 `raw_fact` 中 `ReviewModerated` 的状态和版本。

本地 Compose 实际运行结果：

```text
=== RUN   TestCouponReleaseFactReconcileWithMySQL
    reconciled coupon release=1 status=AVAILABLE for coupon 3 checkout 105
--- PASS: TestCouponReleaseFactReconcileWithMySQL (61.62s)
=== RUN   TestConversationFactsReconcileWithMySQL
    reconciled conversation=2 draft=1 initiated=1 messageSent=1
--- PASS: TestConversationFactsReconcileWithMySQL (4.77s)
=== RUN   TestCommerceFactsReconcileWithMySQL
    reconciled checkout=1 payment=1 fulfillment=1 refund=1 review=1 moderated=1 for checkout 112
--- PASS: TestCommerceFactsReconcileWithMySQL (4.70s)
=== RUN   TestCouponFactsReconcileWithMySQL
    reconciled coupon claim=1 redeem=1 coupon=4 checkout=119
--- PASS: TestCouponFactsReconcileWithMySQL (2.72s)
```

运行环境使用当前仓库重新构建的 `commerce-edge`、`trade-service` 与
`behavior-collector` 镜像，以及重注册后的 `analytics-facts-sink`（topic 映射含
`commerce.messaging.facts.v1`）与 `analytics-behavior-sink`。

## 回归检查

```text
./gradlew --no-daemon :services:commerce:commerce-core:test \
  :services:commerce:trade-service:test :services:commerce:edge:test
go test ./deploy/compose ./deploy/kustomize/base ./analytics/connectors \
  ./services/analytics/behavior-collector/... ./libs/go/mtls/... -count=1
go test -race -count=20 ./tools/commerce-loadtest
python3 -m unittest tools.verify.tests.test_platform_plan_docs -v
make verify-platform-plans
go vet -tags 'e2e_analytics e2e_agent_commerce' ./tests/e2e/
bash -n scripts/rocketmq-local-init.sh
git diff --check
```

以上命令均通过。

## 后续主分支检查修复

- `tools/buildcheck` 的 `TestFulfilmentWorkerIsFailClosed` 改为校验
  `TradeConfiguration` 使用 `PhysicalShipPort::unconfigured` 方法引用，并校验
  `PhysicalShippingConfiguration` 默认通道为 `none` 且选择拒绝履约的 carrier；
  `make build-check` 恢复通过。
- `TestConversationFactsReconcileWithMySQL` 接受 behavior-collector 的 `200` 已接受
  与 `202` 已缓冲两种响应，并核对 `accepted=1` 或 `buffered=1`；本地重跑通过。
- `analytics-connect-init` 提取 `config` 前先去掉结束行尾逗号，使顶层字段顺序变化
  不影响 PUT 请求体；新增 `TestConnectorInitExtractsConfigFromConnectorJSON` 用真实
  连接器 JSON 及其带后续顶层字段的变体执行同一管道并解析比对；本地重跑
  `analytics-connect-init` 退出码 0。

```text
go test ./tools/buildcheck ./deploy/compose -count=1
make build-check
go test -tags e2e_analytics ./tests/e2e -run TestConversationFactsReconcileWithMySQL -count=1 -v
```

## 保留边界

- `deploy/kustomize/base/kustomization.yaml` 的 12 段反亲和 patch 保持逐 Deployment
  声明：Kustomize 单个 patch 无法按资源名替换标签值，`replacements` 在 source 同时选中
  多个 Deployment 时会因多重匹配失败。`spread_test.go` 继续校验每个多副本 Deployment
  都选中自身标签。
- mTLS 实时握手与轮换仍只验证了 `mall-bff -> mall-goods` gRPC 路径；其余服务证书已由
  overlay 签发，应用层鉴权继续使用 OIDC，TLS 挂载属于后续部署工作。
- 本地分析栈为单节点、单 broker、单 ClickHouse，本次结果覆盖本地 Compose 链路验证。

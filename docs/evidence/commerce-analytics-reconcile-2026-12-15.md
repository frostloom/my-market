# 普通商城分析事实真实链路对账：2026-12-15

本次在本地 Compose 分析栈上启动 MySQL、Redis、Kafka、Keycloak、AI 服务、Java
commerce、ClickHouse 与 Kafka Connect，跑通普通商城事实经 Kafka → Connect →
ClickHouse 的真实链路，并与 MySQL 权威表核对。

## 启动缺陷修复

- 真实启动暴露 `kafka-init` 命令中的 `$t` 被 Docker Compose 提前展开为空串，导致
  只创建了一个名为 `--partitions` 的错误 topic，connector 的 DLQ topic 缺失后任务
  初始化失败。
- `deploy/compose/docker-compose.yml` 改为 `$$t` 传给 shell；新增
  `TestKafkaInitKeepsTheTopicLoopVariableForTheShell` 断言 `$$t` 与所有必需 topic
  都在初始化列表中。
- 重跑 `kafka-init` 与 `analytics-connect-init` 后，`analytics-facts-sink` 与
  `analytics-behavior-sink` 每个 connector 的 2 个 task 均为 `RUNNING`。

## 新增真实对账测试

`tests/e2e/commerce_analytics_reconcile_test.go`（`-tags e2e_analytics`）：

- `TestCommerceFactsReconcileWithMySQL`：
  - 使用临时 Keycloak 买家通过 Java Trade 完成加购、结账、支付回调、AI 额度履约、
    提交评价与 mock 退款执行；
  - 对比 MySQL 权威与 ClickHouse `analytics.raw_fact`：
    `CheckoutConfirmed`（按商户单与 `lines[].paid_amount_rmb_minor` 汇总）、
    `PaymentSucceeded`（`paid_amount_rmb_minor`）、
    `FulfillmentCompleted`（按商户单 `delivered_lines[].quantity` 汇总）、
    `RefundSucceeded`（`refund_rmb_minor`）、
    `ReviewSubmitted`（`review_id`、`lineNo`）；
  - 断言事实行数、`event_id` 唯一性和金额/数量一致。
- `TestCouponFactsReconcileWithMySQL`：
  - 创建优惠券模板，经 HTTP 领券，带券预览/确认并支付；
  - 对比 `CouponClaimed` 与 `CouponRedeemed`（含 `discount_rmb_minor`）和
    `coupon_instance.status = REDEEMED`。

真实运行结果：

```text
=== RUN   TestCommerceFactsReconcileWithMySQL
    reconciled checkout=1 payment=1 fulfillment=1 refund=1 review=1 for checkout 12
--- PASS: TestCommerceFactsReconcileWithMySQL (9.04s)
=== RUN   TestCouponFactsReconcileWithMySQL
    reconciled coupon claim=1 redeem=1 coupon=1 checkout=19
--- PASS: TestCouponFactsReconcileWithMySQL (3.69s)
```

## 2026-12-16 追加复验

在当前仓库重新构建 `commerce-edge`、`trade-service`、`behavior-collector` 镜像并重注册
Kafka Connect 连接器后，补充执行新增事实与审核事件对账：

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

本次同时修复 `analytics-connect-init` 更新已有连接器时向 `PUT /config` 发送外层包装的
缺陷，使 `commerce.messaging.facts.v1` 能加入 `analytics-facts-sink` 的 topic 映射并
落库 `raw_fact`。完整修复与检查记录见
`docs/evidence/review-fixes-2026-12-16.md`。

## 边界

- 对话分析行为流已通过 `TestConversationFactsReconcileWithMySQL` 验证
  `ConversationMessageSent` 经 behavior-collector → Kafka → Connect →
  `analytics.raw_behavior` 的回读；其余浏览器行为流沿用对话分析单测与连接器测试。
- 本地分析栈为单节点、单 broker、单 ClickHouse，不代表 HA 结论。

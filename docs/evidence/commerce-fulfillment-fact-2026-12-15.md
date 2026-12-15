# 履约完成事实生产者：2026-12-15

`analytics/contracts/event-catalog.yaml` 已定义 `FulfillmentCompleted`，Query API 的
`review_rate` 分母也依赖该事件；此前没有服务写入。本次在 Trade 履约终态事务内
补齐生产者，并接入共享 `analytics_outbox` 与 Kafka relay。

## 写入规则

- 写入点与数据库事务：
  - `JdbcFulfillmentStore.completeDelivered`：AI 权益、订阅交付的任务更新、效果记录和 `FulfillmentCompleted` 一起提交。
  - `JdbcDeliveryStore.confirm`：实物确认收货的任务状态、`delivery` 记录和 `FulfillmentCompleted` 一起提交。
- 触发条件：同一履约组内所有任务均为 `DELIVERED`、`CANCELLED` 或 `FAILED`，且至少存在一条 `DELIVERED` 任务。`SHIPPED` 等待买家确认收货后再触发，清单只包含 `DELIVERED` 行，已取消或失败的行不进入 `delivered_lines`。
- 事件粒度：履约组可能跨多个商户单，事实按 `(fulfillment_group_id, merchant_order_id)` 拆分写入，保证 payload 中的 `merchant_order_id`、`shop_id`、`merchant_id` 和行号都对应单一商户单。
- 字段对应：
  - 信封：`type=FulfillmentCompleted`、`business_id=merchant_order_id`、`aggregate_id=fulfillment_group_id`、topic `commerce.trade.facts.v1`、分区键 `checkout_id`。
  - payload：`fulfillment_group_id`、`merchant_order_id`、`buyer_subject_id`、`shop_id`、`merchant_id`、`fulfillment_kind`、`delivered_lines[]`；行包含 `line_no`、`product_id`、`quantity`、`review_eligible`。
- 幂等：`event_id` 固定为 `FulfillmentCompleted:<group_id>:<merchant_order_id>`，`analytics_outbox` 主键与 ClickHouse 的 `event_id` 去重共同吸收重试；商户映射读取失败时 `merchant_id` 记为 `0`，与现有 Trade 事实一致。
- 契约更新：`contracts/bindings/kafka.yaml` 的 `commerce.trade.facts.v1` 事件列表加入 `FulfillmentCompleted`；事件目录去重键补充 `payload.merchant_order_id` 以匹配跨商户单拆分粒度。

## 验证

```text
./gradlew :services:commerce:commerce-core:test :services:commerce:trade-service:test --offline
```

新增测试：

- `AnalyticsEnvelopeTest.fulfillmentCompletedCarriesDeliveredLinesAndMerchantOrderAnchor`：信封身份、topic、分区键和交付行字段。
- `TradeAnalyticsFactsPersistenceTest.fulfillmentCompletedIsWrittenForEachMerchantOrderWhenGroupDelivers`（MySQL）：组内最后一个任务交付前不写事实；全部交付后按商户单各写一条，字段、行号和商户映射正确，履约组状态变为 `DELIVERED`。
- `TradeAnalyticsFactsPersistenceTest.fulfillmentCompletedExcludesCancelledUnitsAndWaitsForPhysicalReceipt`（MySQL）：已取消任务不进入 `delivered_lines`；实物 `SHIPPED` 阶段不写事实，确认收货后写入。

## 边界

- 未启动真实 Kafka/ClickHouse/Connect：事实以 `analytics_outbox` 行和信封结构验证，真实链路投递与对账需启动 analytics profile 后运行。
- 功能上线前已处于终态的历史履约组没有回填；后续由增量事实覆盖新完成的履约。

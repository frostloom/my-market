# 对话分析事件生产者与 ClickHouse 分流：2026-12-15

本次补齐对话分析的事件入口，按行为与业务事实两条通道进入 ClickHouse：

- 业务事实 `ConversationDraftCreated`、`ConversationInitiated` 写入
  `analytics_outbox`，由 trade-service 的 analytics relay 投递到
  `commerce.messaging.facts.v1`，再由 `analytics-facts-sink` 落到
  `analytics.raw_fact`。
- 行为元数据 `ConversationMessageSent` 经 behavior-collector 校验后写入
  `commerce.messaging.behavior.v1`，再由 `analytics-behavior-sink` 落到
  `analytics.raw_behavior`。

两类事件只携带会话与观察元数据；消息正文、参与人列表和附件引用留在 MySQL。

## 事件契约与路由

| 通道 | 事件 | Topic | 关键字段 | 分区键 |
|---|---|---|---|---|
| 业务事实 | `ConversationDraftCreated` | `commerce.messaging.facts.v1` | `conversation_id`、`shop_id` | `conversation_id` |
| 业务事实 | `ConversationInitiated` | `commerce.messaging.facts.v1` | `conversation_id`、`buyer_subject_id`、`shop_id` | `conversation_id` |
| 行为元数据 | `ConversationMessageSent` | `commerce.messaging.behavior.v1` | `message_observation_id`、`conversation_id`、`actor_key`、`consent`、`bot` | `conversation_id` |

改动位置：

- `analytics/contracts/event-catalog.yaml` 新增 `ConversationMessageSent` 契约，
  声明最小字段白名单与“只留元数据、正文不入 Kafka”的证据要求。
- `contracts/bindings/kafka.yaml` 新增 `commerce.messaging.facts.v1` 绑定，
  覆盖草稿创建与开启两个事实，并修正连接行为说明。
- `analytics/quality/rules.yaml` 七条规则的 `source_events` 全部纳入
  `ConversationMessageSent`。
- `analytics/connectors/clickhouse-sink.json` 与 `analytics/connectors/README.md`
  将 `commerce.messaging.facts.v1` 路由到 `analytics.raw_fact`。
- `deploy/compose/docker-compose.yml` 的 `kafka-init` 创建
  `commerce.messaging.facts.v1`，`compose_test.go` 固定该 topic。

## 写入实现

- `CommerceFacts` 新增两个构建器：
  - `conversationDraftCreated`：事件 ID `ConversationDraftCreated:<conversationId>`，
    幂等键 `conversation:<conversationId>:draft`，聚合版本 `1`，上下文主体为发起人。
  - `conversationInitiated`：事件 ID `ConversationInitiated:<conversationId>`，
    幂等键 `conversation:<conversationId>:initiated`，聚合版本取开启后的会话版本，
    上下文主体为买家，payload 带买家主体与店铺快照。
- `JdbcMessagingStore.insert` 在同一事务中写入会话行、参与人快照与
  `ConversationDraftCreated`；重复命令键回放返回已有会话且不再写事实。
- `JdbcMessagingStore.open` 在同一事务中执行 `DRAFT→ACTIVE` 条件更新、写入参与人
  快照并记录 `ConversationInitiated`；版本不匹配或重复开启不写事实。事实写入
  抛错时，会话行与状态变更一起回滚。
- Edge 的 `MessagingConfiguration` 导入 Core 的 `AnalyticsOutboxConfiguration`，注入
  `AnalyticsFactOutbox` 装配 `JdbcMessagingStore`，与 coupon/review 事务 Outbox 共用
  同一套写入路径；适配器构造归 Core 配置管理。
- behavior-collector 的 `catalog` 接受 `ConversationMessageSent`，字段仅限
  `message_observation_id`、`conversation_id` 以及自动注入/过滤的
  `actor_key`、`consent`、`bot`；`partitionKey` 优先使用 payload 中的
  `conversation_id`，使同一会话的消息观察进入同一分区。携带 `body` 等额外字段的
  事件返回 `ErrForbiddenField` 且不写 Kafka。

## 验证

```text
go test ./services/analytics/behavior-collector/... ./analytics/connectors ./deploy/compose -count=1
./gradlew --no-daemon :services:commerce:commerce-core:test \
  --tests 'com.frostloom.market.analytics.*' \
  :services:commerce:edge:test \
  --tests 'com.frostloom.market.edge.messaging.ConversationHttpTest'
make verify-platform-plans
```

结果：上述 Go 包测试通过；Gradle 构建成功；平台计划校验 151 个测试通过并校验
26 份文档。新增测试覆盖：

- `TestConversationMessageSentIsMetadataOnlyAndPartitionedByConversation`：
  元数据观察被接受、分区键为 `conversation_id`、正文内容字段被拒绝。
- `AnalyticsEnvelopeTest.messagingFactsCarryOnlyConversationMetadataOnFactsTopic`：
  两个业务事实的 topic、分区键、幂等键、聚合版本、上下文主体与 payload 字段。
- `AnalyticsOutboxPersistenceTest` 两条 MySQL 持久化测试：
  草稿/开启事实与业务状态同事务提交、回放不重复、参与人不进入信封；事实写入
  失败时草稿插入与会话开启都回滚。

## 真实链路回读（2026-12-16）

在当前仓库重新构建 `commerce-edge` 与 `behavior-collector` 镜像、并重跑
`analytics-connect-init` 更新连接器配置后，使用
`TestConversationFactsReconcileWithMySQL -tags e2e_analytics` 在本地 Compose 完成真实
Kafka → Connect → ClickHouse 回读：

```text
=== RUN   TestConversationFactsReconcileWithMySQL
    reconciled conversation=2 draft=1 initiated=1 messageSent=1
--- PASS: TestConversationFactsReconcileWithMySQL (4.77s)
```

测试经 Edge HTTP 创建并开启会话，核对 MySQL `conversation` 状态为 `ACTIVE`，再经
behavior-collector `/v1/events:batch` 写入一条元数据观察，核对 `analytics.raw_fact`
中的 `ConversationDraftCreated`、`ConversationInitiated` 以及
`analytics.raw_behavior` 中的 `ConversationMessageSent`。复验同时修复了
`analytics-connect-init` 更新已有连接器时向 `PUT /config` 发送包装对象的缺陷，使
`commerce.messaging.facts.v1` 进入 `analytics-facts-sink` 的 topic 映射。

## 边界

- 消息正文保留在 MySQL `conversation_message`；Kafka 载荷只包含会话与观察元数据、
  参与人列表与附件引用不进入信封。

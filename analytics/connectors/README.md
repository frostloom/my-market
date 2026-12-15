# Kafka → ClickHouse 连接器（固定版本）

两个 Sink，一个事实流、一个行为流，落到同一库里的两张原始表：

| Connector | Topics | 目标表 |
|---|---|---|
| `analytics-facts-sink` | `commerce.trade.facts.v1`、`commerce.marketing.facts.v1`、`commerce.review.facts.v1`、`commerce.messaging.facts.v1`、`seckill.orders` | `analytics.raw_fact` |
| `analytics-behavior-sink` | `commerce.behavior.v1`、`commerce.messaging.behavior.v1` | `analytics.raw_behavior` |

## 版本

固定 `clickhouse-kafka-connect` **v1.7.0**（release zip SHA-256
`3bbca83137793ff1f75485c4fc0a48ba74e4d5a0826e3e5304eb50bd20b573ab`），跑在
Confluent Platform 7.7.1 的 Connect worker 上（Connect API 3.x，JDK 17），
对接冻结的 Kafka 3.7.0。镜像由 `Dockerfile` 构建，tag 与 zip 校验失败即构建失败。

计划约束"首版 Kafka→ClickHouse 使用固定版本 Kafka Connect Sink；不引入 Flink/Paimon"，
所以这里没有任何 `latest` 或版本范围。

## 投递语义：at-least-once + 主键去重

`exactlyOnce` 是 `false`，这是刻意的，也如实写在质量规则里：

- Connect 的 offset 提交与 ClickHouse 写入不是同一个事务，崩溃后重放是正常路径；
- 去重由表的 `ReplacingMergeTree(event_id)` 主键承担，而不是由连接器承担；
- 查询侧一律 `FINAL`（见 `analytics/clickhouse/models`），合并前也不重复；
- 因此"恰好一次"是对**查询结果**的承诺，不是对写入次数的承诺。

任何声称"写入恰好一次"的配置都会在连接器崩溃后变成一条无法验证的断言；
这里选择可被 crash 测试证明的那一种。

## 未知 Schema / 坏记录

`errors.tolerance` 是 `none`，**并且配了死信队列**：一条坏记录不会让 Sink
静默跳过，也不会让任务永久 FAILED 把整条流停住——它被写进隔离 topic，任务继续。
这就是线上那次 offset 冻结的修复：只设 `none` 而没有 DLQ 时，第一条坏记录会让
任务 FAIL，它后面所有 topic 的记录一起停摆。

- facts sink 隔离到 `analytics.facts.dlq`，behavior sink 隔离到
  `analytics.behavior.dlq`；
- `errors.deadletterqueue.context.headers.enable=true`，隔离记录带拒绝原因的
  header，运维不需要猜；
- 两个 topic 由 compose 的 `kafka-init` 创建——连接器写一个不存在的 topic 会
  变成它本想避免的那种永久失败。

`sink_config_test.go` 钉住这三件事，配置退回"none 且无 DLQ"会让测试失败。

## 注册

```bash
curl -X POST -H 'Content-Type: application/json' \
  --data-binary @analytics/connectors/clickhouse-sink.json \
  http://127.0.0.1:8083/connectors
```

`${CLICKHOUSE_*}` 由部署注入（compose 的 `envsubst` 或 Kustomize 的 env）。

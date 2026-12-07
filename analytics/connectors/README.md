# Kafka → ClickHouse 连接器（固定版本）

两个 Sink，一个事实流、一个行为流，落到同一库里的两张原始表：

| Connector | Topics | 目标表 |
|---|---|---|
| `analytics-facts-sink` | `commerce.trade.facts.v1`、`commerce.marketing.facts.v1`、`commerce.review.facts.v1`、`seckill.orders` | `analytics.raw_fact` |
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

`errors.tolerance` 是 `none`：一条坏记录不会让 Sink 静默跳过并继续提交 offset。
需要隔离时用 Connect 的 DLQ（`errors.deadletterqueue.topic.name`）单独配置，
隔离记录只保留身份与原因，不保留原文——原文常常正是它被拒的原因。

## 注册

```bash
curl -X POST -H 'Content-Type: application/json' \
  --data-binary @analytics/connectors/clickhouse-sink.json \
  http://127.0.0.1:8083/connectors
```

`${CLICKHOUSE_*}` 由部署注入（compose 的 `envsubst` 或 Kustomize 的 env）。

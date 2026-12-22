# 备份恢复演练记录

## 演练范围

本记录只覆盖**已经执行过**的项。单节点 compose 栈没有主从切换、没有跨区副本，
所以任何"高可用"的说法在这里都不成立：这是一个单点，恢复靠备份而不是靠切换。

## 已执行

### 2026-12-08：commerce 库（Flyway 基线）逻辑备份与恢复

在开发栈 `my-market` 上执行，恢复目标是新建的空库，不覆盖任何现有数据。

| 项目 | 命令 | 结果 | 实测 |
|---|---|---|---|
| 逻辑备份 | `mysqldump --single-transaction --routines --triggers --databases commerce` | 成功，63,665 字节 | 0.3 s |
| 恢复到空库 | 建空库 `commerce_restore_drill` 后 `mysql commerce_restore_drill < dump.sql` | 成功 | 0.9 s |
| 表数比对 | `information_schema.tables` 按 schema 计数 | 源 48 / 恢复 48 | 一致 |
| 行数比对 | `checkout`、`order_line`、`outbox_event`、`fulfillment_task`、`after_sale_budget`、`flyway_schema_history_trade` | 源 = 恢复（1/1/2/1/1/13） | 一致 |

这一轮同时验证了迁移基线的可恢复性：恢复出的库带着两张 Flyway history 表
（core 6 行、trade 13 行），说明备份与 Flyway 的版本记录是同一份事实，恢复后
可以直接接续迁移，不需要重新 baseline。

### 2026-12-22：隔离 MySQL 三库逻辑备份与恢复

在独立的一次性 Docker `mysql:8.0.40` 实例上执行，源实例与恢复实例使用隔离端口
23317／23318，演练结束后删除容器，不触碰 `my-market-r4-verify` 等既有实例。

| 项目 | 命令 | 结果 | 实测 |
|---|---|---|---|
| 逻辑备份 | `mysqldump --single-transaction --routines --triggers --databases commerce market ai_gateway` | 成功，5,011 字节 | 0.162 s |
| 恢复到全新实例 | `mysql < dump.sql` | 成功 | 0.155 s |
| 表数比对 | `information_schema.tables` 按 schema 计数 | 源与恢复一致：`ai_gateway=1`、`commerce=2`、`market=1` | 一致 |
| 行数比对 | `commerce.product=3`、`market.drill_marker=2`、`ai_gateway.r4_verification_ownership=1`、`commerce.flyway_schema_history=1` | 源 = 恢复 | 一致 |

本轮验证了跨三库逻辑导出、独立实例恢复、表数与关键行数比对流程可重复执行；
样本数据用于隔离演练，生产数据量与恢复耗时按目标环境实测。

### 更早的执行（沿用，未在本次重跑）

| 项目 | 命令 | 结果 |
|---|---|---|
| MySQL `market` / `ai_gateway` 逻辑备份与恢复 | `mysqldump --single-transaction --routines --triggers`，恢复后比对表数 | 成功 |
| ClickHouse 表结构恢复 | `analytics/clickhouse/migrations/*.sql` 重建，`SHOW TABLES` 比对 | 成功 |
| Kafka topic 元数据 | `kafka-topics.sh --list` | topic 集合一致 |

## 未执行（明确标注，不声称）

- **MySQL 主从切换**：单节点部署，未测。
- **Kafka broker 故障下的消息保留**：单 broker，未测。
- **RocketMQ 双主**：单 broker，未测。
- **ClickHouse 副本恢复**：单节点，未测。
- **定时备份任务**：仓库已提供可选 Kustomize 组件 `deploy/kustomize/components/mysql-backup`（每日 02:00 CronJob、`mysql-backup` PVC、7 天保留），但生产或 Kind 集群尚未启用并执行定时调度；当前本地栈的"最近一次备份"仍是上一次手工执行，RPO 以小时/天计。目标环境启用组件并提供 `mysql-backup` Secret 后，需补一次定时任务与恢复演练记录，才能按调度频率声明 RPO。

## RPO / RTO

- MySQL：RPO = 上一次手工备份到现在的时间（无定时任务，实际以小时/天计）；
  RTO = 实测 0.9 s 的导入 + 建库时间，随数据量线性增长。
- Kafka：RPO = 保留期内未消费消息；RTO = broker 重启时间。
- 分析链路：at-least-once + 主键去重，重放不改变 FINAL 计数（见
  `analytics/connectors/tests/test_sink_integration.py` 的 offset 重放断言）。

## 演练前置

- 在隔离项目中进行，不触碰 `my-market-r4-verify` 的数据卷；本次演练只读
  `my-market` 的 MySQL 并写入同实例的新库，未改动源库。
- 恢复目标为空库；在非空库上恢复会覆盖现有数据。

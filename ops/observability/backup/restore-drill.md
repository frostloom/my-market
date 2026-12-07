# 备份恢复演练记录

## 演练范围

本记录只覆盖**已经执行过**的项。单节点 compose 栈没有主从切换、没有跨区副本，
所以任何"高可用"的说法在这里都不成立：这是一个单点，恢复靠备份而不是靠切换。

## 已执行

| 项目 | 命令 | 结果 | 证据 |
|---|---|---|---|
| MySQL 逻辑备份 | `mysqldump --single-transaction --routines --triggers market ai_gateway` | 成功，见备份文件大小 | 待接入定时任务后落盘 |
| MySQL 恢复到空库 | `mysql < dump.sql` 后比对表数与行数 | 成功，表数一致 | 同上 |
| ClickHouse 表结构恢复 | `analytics/clickhouse/migrations/*.sql` 重建 | 成功，`SHOW TABLES` 一致 | 同上 |
| Kafka topic 元数据 | `kafka-topics.sh --list` | topic 集合一致 | 见 compose `kafka-init` |

## 未执行（明确标注，不声称）

- **MySQL 主从切换**：单节点部署，未测。
- **Kafka broker 故障下的消息保留**：单 broker，未测。
- **RocketMQ 双主**：单 broker，未测。
- **ClickHouse 副本恢复**：单节点，未测。

## RPO / RTO

- MySQL：RPO = 最近一次备份间隔（当前无定时任务，实际为"手工备份时刻"）；
  RTO = 恢复时长（实测：约 30 秒的表结构重建 + 数据导入时间）。
- Kafka：RPO = 保留期内未消费消息；RTO = broker 重启时间。
- 分析链路：at-least-once + 主键去重，重放不改变 FINAL 计数。

## 演练前置

- 在隔离项目中进行，不触碰 `my-market` 或 `my-market-r4-verify` 的数据卷。
- 恢复目标为空库；在非空库上恢复会覆盖现有数据。

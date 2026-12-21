# ClickHouse 升级与迁移

## Detection
升级触发条件：新增 `analytics/clickhouse/migrations/*.sql`、调整 Kafka Connect 连接器配置，或 Query API 需要新的列/投影。升级前确认 `ClickHouseUnavailable` 没有活动告警，核对当前版本、表结构、连接器任务状态与磁盘余量。

## Containment
先在隔离环境或备份快照上验证迁移 SQL；升级窗口内暂停连接器重注册以外的结构变更。分析查询可继续返回既有结果；在线交易链路与 ClickHouse 解耦，不因分析库升级回滚业务服务。

## Recovery
1. 按编号顺序应用全部迁移，最后一个已包含 `0004_context_columns.sql`：
   ```bash
   for file in analytics/clickhouse/migrations/*.sql; do
     clickhouse-client --host "$CLICKHOUSE_HOST" --multiquery < "$file"
   done
   ```
2. 更新两个 Kafka Connect 连接器配置，确保 `clickhouseSettings` 带 `input_format_json_read_objects_as_strings=1`，然后重启或重新注册连接器并等待任务状态变为 `RUNNING`。
3. 如果升级只涉及新增列或修改默认表达式，保留原列并重复执行幂等 SQL；需要回退时先停止连接器写入，再使用升级前快照恢复。历史行没有保存原始 `context` 时，主体列保持 `NULL`，由迁移后的新行自动展开。

## Verification
执行 `SHOW TABLES FROM analytics`，确认 `raw_behavior`、`raw_fact`、`raw_seckill`、`quarantine`、`attribution_clicks` 存在；查询 `SELECT count() FROM analytics.raw_fact FINAL` 与 Kafka 已消费 offset 对账；检查新写入事件与结算事实的 `subject_id`、`workspace_id`、`session_id` 与 `context` 字段一致；确认两个连接器任务无失败、DLQ 无新增记录、Query API 指标目录与分组样本查询返回 200。

## Escalation
30 分钟未恢复升级到平台负责人与分析负责人；涉及 Kafka Connect 数据倾斜或丢失风险时暂停连接器并保留错误日志与 offset。

## RPO / RTO
分析链路采用 at-least-once 与主键去重，Kafka 保留期内的数据可重放；RPO 等于 Kafka 保留期（当前集群未实测具体时长），RTO 为目标集群恢复 + 迁移执行 + 连接器重放耗时。生产升级前需完成一次带数据量的恢复演练并记录实测值。

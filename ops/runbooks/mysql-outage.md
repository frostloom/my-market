# MySQL 不可用

## Detection
告警 MySQLUnavailable。确认是网络、连接池耗尽还是实例故障。

## Containment
先停止所有写入路径的自动重试，避免故障恢复瞬间的连接风暴；只读接口可继续。

## Recovery
实例恢复后先验证 schema 与数据完整性，再放开写入。

## Verification
读写恢复、无重复结算、迁移历史表一致。

## Escalation
10 分钟未恢复升级到 DBA 与平台负责人。

## RPO / RTO
单实例部署未测主从切换，RPO 为最近一次备份（见备份恢复演练记录），RTO 为实例恢复加验证时间。

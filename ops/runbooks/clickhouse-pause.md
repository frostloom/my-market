# ClickHouse 暂停

## Detection
告警 ClickHouseUnavailable。确认是实例停止还是查询过载。

## Containment
分析查询全部返回 503；在线业务不受影响，不要为此回滚业务服务。

## Recovery
恢复实例后让 Kafka Connect Sink 自行重放，不手工补数据。

## Verification
FINAL 计数与事件数一致、重复率在声明范围内。

## Escalation
1 小时未恢复升级到分析负责人。

## RPO / RTO
分析链路为 at-least-once + 主键去重，RPO 为 Kafka 保留期（未测具体时长），RTO 为实例恢复加重放时间。

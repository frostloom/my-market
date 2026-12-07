# RocketMQ 积压与死信

## Detection
告警 RocketMqConsumerBacklogHigh / RocketMqDlqGrowth。死信出现即代表一条任务无法按原路径完成，先看死信 payload 的失败原因，不要批量重放。

## Containment
停止对该 group 的自动重试；把死信隔离到 inbox_failure，保留原始身份与原因，不保留被拒载荷。

## Recovery
修复原因（通常是契约或库存冲突）后，按稳定业务 ID 单条重放；同一 reservation/order 只允许一个执行者。

## Verification
死信队列不再增长、积压回落到阈值内、对应业务表恰好一次生效。

## Escalation
30 分钟未恢复升级到平台负责人；涉及秒杀或履约时通知交易负责人。

## RPO / RTO
单 broker 部署未测 broker 崩溃的 RPO；已提交到业务库的任务不会因 broker 重启丢失，RTO 为消费者恢复时间。

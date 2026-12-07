# Kafka 消费落后

## Detection
告警 KafkaConsumerLagHigh：`kafka_consumergroup_lag_sum > 10000` 持续 15 分钟。先区分两种原因：流量上升（生产速率同步上升）还是消费者停滞（生产速率不变、lag 线性增长）。

## Containment
消费者停滞时不要重启全部副本：先停掉正在重复投递的实例，避免同一分区被两个实例处理。lag 持续增长且影响支付/履约时，把该 topic 的消费者切到只读诊断，不让它继续提交 offset。

## Recovery
确认根因后恢复：分区再平衡完成、lag 开始下降。若是下游慢导致，先恢复下游再放开消费。

## Verification
lag 回到阈值内、无新死信、消费者组内所有成员活跃。

## Escalation
若 30 分钟内未恢复，升级到平台负责人；若涉及支付或履约事实，同时通知交易负责人。

## RPO / RTO
当前部署为单 broker，未测 broker 故障下的 RPO；消费者重启不丢已提交 offset，RTO 取决于下游恢复时间（实测：消费者重启后 2 分钟内追上）。

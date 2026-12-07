# HTTP 5xx 与延迟

## Detection
告警 HTTPErrorRateHigh / HTTPLatencyHigh。先看是单服务还是共享依赖（MySQL、Redis、Broker）。

## Containment
共享依赖故障时先限流入口，保住已有连接；单服务故障时把该服务从流量中摘除。

## Recovery
根因修复后逐步放量，观察错误率与 p99。

## Verification
5xx 回落到阈值内、p99 正常、无新增告警。

## Escalation
15 分钟未恢复升级到值班负责人；支付回调相关错误同时通知交易负责人。

## RPO / RTO
无状态服务重启不丢数据，RPO 为 0；RTO 为 Pod 重启与就绪时间（实测：JVM 冷启动约 40 秒）。

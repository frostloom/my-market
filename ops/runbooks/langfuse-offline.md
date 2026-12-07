# Langfuse 离线

## Detection
告警 LangfuseExporterDropping。确认是 Langfuse 服务故障还是 exporter 背压。

## Containment
exporter 有界缓冲，超出即丢弃并计数；不要为恢复追踪而阻塞模型响应。

## Recovery
Langfuse 恢复后 exporter 自动续传缓冲内 span。

## Verification
丢弃计数停止增长、追踪可见。

## Escalation
持续丢弃超过 1 小时升级到平台负责人。

## RPO / RTO
追踪为 best-effort，RPO 为丢弃窗口（未测），RTO 为服务恢复时间。

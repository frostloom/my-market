# Redis 故障与切换

## Detection
告警 RedisUnavailable。确认是单节点重启还是主从切换。

## Containment
限流与幂等短状态不可用时，入口 fail-closed 或降级到数据库校验；不要放行未校验的秒杀请求。

## Recovery
节点恢复后预热连接池与热点键。

## Verification
限流与幂等恢复、无重复下单。

## Escalation
15 分钟未恢复升级到平台负责人。

## RPO / RTO
单节点部署未测主从切换，RPO 为最近一次 AOF 落盘（默认 everysec，最多丢约 1 秒），RTO 为节点重启时间。

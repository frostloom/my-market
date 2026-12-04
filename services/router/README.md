router：AI 域上游选路与熔断（代码位于根模块 `github.com/frostloom/my-market`）。

gateway 在每次推理前调本服务，拿一个**当前健康**的上游 provider。本服务不转发流量，只做决策。

## 端口

`:9102` HTTP。`/healthz` 供 compose 探活。

## 选路

`Route()` 只返回同时满足两个条件的 provider：

1. DB 里 `status = active`
2. 当前允许放行（未处于 OPEN 熔断态）

在多候选之间做**加权随机**，权重来自 provider 记录。

## 熔断状态机

三态：`CLOSED → OPEN → HALF-OPEN`。

| 条件 | 行为 |
|---|---|
| 无 Redis | 本进程连续失败 `defaultFailThreshold`（5）次 → OPEN，冷却 `defaultCooldown`（10s）后进 HALF-OPEN |
| 有 Redis | 只累计**一分钟窗口内**的平台失败；成功和用户侧拒绝（4xx）不记 |
| 一分钟内满 `AutobanAfter` 次 | 把 MySQL 里的上游标成停用（AutoBan 持久化），直到探测成功才重新打开 |
| 未满 | 窗口结束计数自然消失 |

阈值可经 `ROUTER_*` 环境变量覆盖（场景脚本会调小以加速复现）。

## 探测

`probe.go` 负责 HALF-OPEN 时对上游发探测请求；成功即回 CLOSED，失败回到 OPEN。

## 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `ROUTER_PORT` | `9102` | |
| `CONTROL_PLANE_TOKEN` | 必填 | 缺失则启动即退出 |
| `MYSQL_DSN` | 必填 | `ai_gateway` 库（provider 表） |
| `REDIS_ADDR` / `REDIS_PASSWORD` | — | 窗口计数；不配则退化为进程内连续失败熔断 |

## 测试

```bash
CGO_ENABLED=0 go test ./services/router/... -count=1
```

熔断状态机有纯逻辑测试（不连 DB，用 30ms cooldown 快速走 HALF-OPEN）；AutoBan 持久化另有 Redis 集成测试。

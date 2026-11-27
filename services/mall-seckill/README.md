# mall-seckill

秒杀域的两个独立进程入口，共用根 Go 模块与本服务 `internal/` 包。当前为 R4 Task 1 可启动骨架：API 注册生成的 `UnimplementedSeckillServiceServer`（三个业务 RPC 返回 Unimplemented），消费者尚不连接/消费 Kafka；两者的 `/healthz` 只表示进程存活，不表示依赖就绪或秒杀链路可用。

| 进程 | 入口 | 地址环境变量（默认值） |
|---|---|---|
| API | `main.go` | `SECKILL_GRPC_ADDR=:9113`、`SECKILL_HTTP_ADDR=:9114`（HTTP 仅 `/healthz`） |
| 消费者 | `cmd/consumer/main.go` | `SECKILL_CONSUMER_HTTP_ADDR=:9115`（HTTP 仅 `/healthz`） |

两个入口都必须由环境注入 `MARKET_MYSQL_DSN`，缺失时 Fatal 退出且不打印 DSN。此阶段只检查注入，不打开数据库，也不连接 Redis/Kafka。SIGINT/SIGTERM 触发优雅停机，5 秒后关闭未完成连接。

构建：

```bash
CGO_ENABLED=0 go build ./services/mall-seckill
CGO_ENABLED=0 go build ./services/mall-seckill/cmd/consumer
```

Compose `mall` profile 含 `mall-seckill` 与 `mall-seckill-consumer`；共用 `deploy/docker/mall-service.Dockerfile`，后者以 `CMD=consumer` 选择子入口。宿主发布 API gRPC `9113` 与消费者健康口 `9115`；API 健康口 `9114` 仅供容器内探活。

共享代码布局（目前只含包职责声明，不实现后续任务）：

- `internal/store`：MySQL 存储与事务边界。
- `internal/seckill`：Redis 原子扣减、判重与凭证。
- `internal/app`：gRPC 应用编排。
- `internal/consumer`：Kafka 消费与异步订单落库编排。

进程与服务内边界依据：[R4 spec §13](../../docs/superpowers/specs/2026-11-27-R4-秒杀系统-design.md#13-设计修正2026-11-28preflight-裁定)。gRPC 契约源在 `proto/mall/v1/seckill.proto`，通过根 `make proto` 生成到 `services/mall-gen/mallv1`。

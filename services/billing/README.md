billing：AI 域计费权威（代码位于根模块 `github.com/frostloom/my-market`）。

钱只由本服务记账。其余服务（gateway / agent / mall-order / mall-bff）**碰不到账本**，只能通过本服务的 gRPC 读写余额。这个边界由 `pkg/importguard` 白名单在编译期守住——`services/billing/internal/` 下的 server/lua/reconciler/consumer/outbox 不可被任何其他服务 import。

## 进程与端口

| 进程 | 入口 | 地址 | 说明 |
|---|---|---|---|
| 主服务 | `cmd/billing` | `:9101` gRPC | 控制面 RPC，全部要求 `X-Control-Token` |
| 同上 | | `:9103` HTTP | admin 观测口：`/healthz`、`/metrics`、管理员会话 |
| 事件消费者 | `cmd/event-consumer` | — | 消费 Kafka `billing.events`，批量落账 |
| 对账器 | `cmd/reconciler` | — | 扫在途账单、分类、重建 Redis 投影 |

compose 只起主服务（`--profile ai`）；消费者与 reconciler 目前由测试/运维手工起，未进默认栈。

## 核心模型：Reserve / Settle / Reverse

推理调用走三段式预扣，全部幂等（`uk_request_phase`）：

1. **Reserve** — Lua 原子预扣，Redis 是热路径事实源。指纹不匹配的重放被拒。
2. **Settle** — 按实际 usage 结算，差额退回或补扣。
3. **Reverse** — 调用失败时全额回滚。

另有五个**加法 RPC**（不与 Reserve 竞争）：`Credit`（充值入账）、`Refund`（退款）、`ActivateSubscription`（月卡激活）、`CancelSubscription`（退订，当期不退费）、`RedeemBalanceVoucher`。

## 批量落账与 Redis 投影

`BILLING_LEDGER_BATCH_SECONDS`（默认 5s）下，Reserve 先扣 Redis，账单行延后落 MySQL。这段时间里 Redis 是权威、账本列滞后，不变量是：

```
redis_balance = ledger_column + pending_delta
```

任何从账本列重建 Redis 的路径都必须在 `batch.behind(tenant)` 时**拒绝重建**，否则会把已扣的钱退回去（`rebuildCash` 的单点守卫就是为此而设，见 REVIEW-2026-11-21 H1/H2）。

## 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `BILLING_PORT` | `9101` | gRPC |
| `BILLING_ADMIN_PORT` | `9103` | HTTP 观测/管理 |
| `CONTROL_PLANE_TOKEN` | 必填 | 缺失则启动即退出 |
| `MYSQL_DSN` | 必填 | `ai_gateway` 库 |
| `REDIS_ADDR` / `REDIS_PASSWORD` | — | 余额投影 |
| `KAFKA_BROKERS` | `kafka:9092` | 账单事件流 |
| `BILLING_LEDGER_BATCH_SECONDS` | `5` | 批量落账窗口 |
| `SUB_RENEW_INTERVAL_SEC` | `60` | 订阅续期扫描间隔 |

## 账本与 schema

权威 DDL 在 `services/billing/scripts/schema.sql`（`ai_gateway` 库）。商城域的 `market` 库与之同实例不同 schema，**禁止跨 schema 写入**。

## 测试

```bash
CGO_ENABLED=0 go test ./services/billing/... -count=1
```

AI 域整体走失败名基线棘轮：`bash tools/verify/ci-gotest-baseline.sh tools/verify/ci-baseline-ai-gateway.txt`（只拒绝基线之外的新增失败）。

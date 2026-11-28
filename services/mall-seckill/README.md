# mall-seckill

秒杀域的 API 与异步消费者两个独立进程，外加一个运维 CLI，共用根 Go 模块与本服务 `internal/` 包。R4 已实现完整业务链路（活动预热、Redis 原子扣减、Kafka 削峰、异步落库建单、权威超时回补、只读对账、显式冲突恢复）；R4 的**性能验收未通过**，见文末状态分区。

## 进程与入口

| 进程 | 入口 | 地址环境变量（默认值） |
|---|---|---|
| API | `main.go` | `SECKILL_GRPC_ADDR=:9113`、`SECKILL_HTTP_ADDR=:9114`（HTTP 仅 `/healthz` 依赖就绪探针） |
| 消费者 | `cmd/consumer/main.go` | `SECKILL_CONSUMER_HTTP_ADDR=:9115`（`/healthz`、`/status`；`/status` 含各类计数、`outbox_pending`、`compensation_pending` 与 `ready`） |
| 运维 CLI | `cmd/seckillctl/main.go` | 见下方子命令 |

两个常驻进程都**真实连接依赖**并做启动检查：`MARKET_MYSQL_DSN`（必填，缺失或格式非法即退出且不打印 DSN）、`REDIS_ADDR`/`REDIS_PASSWORD`、`KAFKA_BROKERS`/`SECKILL_TOPIC`、`ORDER_ADDR`（mall-order gRPC）与 `GOODS_ADDR`（mall-goods gRPC）；消费者额外要求 `CONTROL_PLANE_TOKEN`（三个内部 RPC 都带且只带一个 `x-control-token`）。任一依赖在启动或周期检查中不可用即 Fatal/退出，`/healthz` 反映的是**依赖就绪**，不只是进程存活。SIGINT/SIGTERM 触发优雅停机，5 秒后强制关闭未完成连接。

gRPC 业务 RPC（`proto/mall/v1/seckill.proto`，经根 `make proto` 生成到 `services/mall-gen/mallv1`）：

- `Buy(activity_id, tenant_id)` → 202 `queued` + 21 字符凭证（`M`+14 位时间戳+6 位序列，即 order_no）；热路径零 MySQL，一次 Lua 完成判重/判库存/扣库存/写 pending。
- `ListActivities()` → 在线活动 + 实时余量 + 商品信息（读侧调 mall-goods）。
- `GetVoucher(voucher, tenant_id)` → `queued|pending_payment|paid|fulfilled|timeout|cancelled`。**`pending_payment` 只在建单 outbox 已完成后返回**，避免客户端拿到尚不存在的 `order_no` 去支付而 404；其余状态一旦落库即不回退。

## 消费者后台循环（`internal/consumer`）

| 循环 | 作用 |
|---|---|
| Kafka 消费 | 逐条 fetch→落库（`seckill_orders` + `sold_stock` + 建单 outbox，单事务）→成功后同步提交；不确定错误保留 pending 重试同一消息 |
| outbox 建单 | 调 mall-order `CreateSeckillOrder` 建 `kind=3` 订单；失败指数退避，5 次后 quarantine（ERROR 日志为审计源） |
| 超时回补 | 扫描候选→mall-order 权威 `ExpireSeckillOrder` 裁决→原子 `status=timeout`+计数器+restock outbox→restock Lua 幂等回补，**不清买家标记** |
| 状态同步 | 10s 同步已落库票据与 mall-order 权威状态（paid/fulfilled/closed） |
| pending 重发 | 60s 后最多重发 3 次；`pending_tries` 独立计数；有补偿意图的凭证不重发 |
| **冲突补偿** | 只处理 `resolve-conflict` 生成的 kind=3 意图：按原 pending 快照 compare-delete 回补 1 件，保留买家标记；restocked Set 作稳定标记保证重启后恰好一次 |

## 运维 CLI（`cmd/seckillctl`）

同一 API 的 `MARKET_MYSQL_DSN`/`REDIS_ADDR`/`REDIS_PASSWORD`；不连 Kafka/RPC。

- `warmup|end|status -activity=<id>`：预热、结束、只读状态。`end` 仅在无活票据/无在途 pending/无未完成 outbox 时清理，永久 closed 标记不清除。
- `reconcile [-json]`：**只读**对账，差异 exit 1、错误 exit 2；不自动修复。`SECKILL_RECONCILE_STALE` 默认 `5m` 且必须为正。覆盖 `create_pending`、`compensate_pending`、`restock_pending`、`stale_pending`、`draft_snapshot`（预热 SQL 失败留下的 draft+Redis 快照）、`stock_mismatch` 等类别。`status` 的库存/pending 缺键为 JSON null，`outbox_counts` 按 create_order/restock/compensate × 状态 1/2/3 分布。
- `resolve-conflict -activity=<id> -voucher=<v>`：**唯一**显式、可审计的 BuyerConflict 恢复入口。校验原 pending 快照、同活动/租户的**另一张**耐久票据、该凭证无订单/无建单意图、买家标记归属；通过后写入 kind=3 补偿意图（幂等），由消费者执行回补。任何条件缺失即拒绝且不做任何修改。**不用于超时**（超时走权威过期+restock）。

## 构建

```bash
CGO_ENABLED=0 go build ./services/mall-seckill
CGO_ENABLED=0 go build ./services/mall-seckill/cmd/consumer
CGO_ENABLED=0 go build ./services/mall-seckill/cmd/seckillctl
```

Compose `mall` profile 含 `mall-seckill` 与 `mall-seckill-consumer`；共用 `deploy/docker/mall-service.Dockerfile`，后者以 `CMD=consumer` 选择子入口。宿主发布 API gRPC `9113` 与消费者健康口 `9115`；API 健康口 `9114` 仅供容器内探活。

共享代码布局：

- `internal/store`：MySQL 存储、事务边界、outbox（建单/回补/补偿）、对账、预热/结束。
- `internal/seckill`：Redis Lua（buy/release/restock/warmup/closing/opening/drop/compensate）、key 布局、Kafka producer。
- `internal/app`：gRPC 应用编排（Buy/List/GetVoucher）。
- `internal/consumer`：Kafka 消费与全部后台循环。

进程与服务内边界依据：[R4 spec §13](../../docs/superpowers/specs/2026-11-27-R4-秒杀系统-design.md#13-设计修正2026-11-28preflight-裁定)。

## 交付状态分区（不要混读）

- **代码实现**：上述链路全部实现并有测试（本轮全量回归 306 顶层用例 PASS / 0 FAIL / 0 SKIP，另有 321 子用例；schema 应用区分 fresh/9→10/10 三路，用假 docker 校验真实 SQL）。
- **历史冒烟**：`scripts/smoke-r4.sh` 曾在私有 `my-market-r4-verify` 项目上 PASS（2026-11-28，见 `docs/plans/2026-11-28-R4-压测报告.md`）；父栈未改动。
- **最新镜像未验证**：冒烟与压测运行的是 `b3e61b7` 时代镜像；其后 `024a5c0`（信用上限）与 `9c84fd8`（item_type 收紧）只经单元/聚焦测试，**未在镜像上重跑**。本修复波次也未获授权再跑压测。
- **性能验收未通过（BLOCKED）**：严格 10000 实测在飞未达（历史 calls 9978 / wire 9859）、preparation 有 1130 次 500（MySQL Error 1040，根因未隔离）、accepted P99 125.202ms > 100ms；持续 QPS/10min/商品与下单 P99 未测（**不因依赖 R3 而不算未验证**，只有 HPA 扩容曲线依赖 R3）。不得把单次突发正确性当作性能通过。

## 已知残留风险（已披露，未在本波次修复）

- **M2 凭证/普通订单号命名空间共用**：两者都是 `M+14 位时间戳+6 位序列`，mall-order 以 `order_no` 全局查询。若同秒内普通订单的随机后缀恰好等于某张秒杀凭证，`CreateSeckillOrder` 会因 kind 不匹配持续返回快照冲突，建单 outbox 5 次退避后 quarantine，该票据不再自动收敛（活动也无法 End），只能人工处置。概率约为活跃券数/1e6。修复需改动保留的凭证格式或 mall-order 全局编号协议，超出本波次安全范围；**无自动恢复**。
- **M3 券序列键无 TTL**：`seckill:voucher_seq:{prefix}` 每秒最多一个，`drop.lua` 的 DEL 列表不含它，长期在共享 Redis 上单调累积（无上限、无清理命令）。加 TTL 会与凭证唯一性窗口耦合，需单独设计；**无自动清理**。
- **M6 pending 查询 1000 键预算悬崖**：`GetVoucher` 的读侧回退以 SCAN 遍历全局 `seckill:pending:*`，预算 100 次 SCAN / 1000 键 / 2s；超过即返回可重试的 503（`MALL_50003`，`retryable=true`），**绝不返回 404**；已落库票据走 SQL 不受影响。根治需要 voucher→activity 的持久索引，属未评审的 Redis 全局迁移，本波次不做。容量边界已在 `internal/app/service.go` 常量与注释中标注。

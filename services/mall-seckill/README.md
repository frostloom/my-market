# mall-seckill

秒杀域的 API 与异步消费者两个独立进程，外加一个运维 CLI，共用根 Go 模块与本服务 `internal/` 包。R4 已实现完整业务链路（活动预热、Redis 原子扣减、Kafka 削峰、异步落库建单、权威超时回补、只读对账、显式冲突恢复）；R4 的**性能验收未通过**，见文末状态分区。

## 进程与入口

| 进程 | 入口 | 地址环境变量（默认值） |
|---|---|---|
| API | `main.go` | `SECKILL_GRPC_ADDR=:9113`（仅服务网络）、`SECKILL_HTTP_ADDR=:9114`（依赖就绪及聚合指标） |
| 消费者 | `cmd/consumer/main.go` | `SECKILL_CONSUMER_HTTP_ADDR=:9115`（`/healthz`、`/status`；`/status` 含各类计数、`outbox_pending`、`compensation_pending` 与 `ready`） |
| 运维 CLI | `cmd/seckillctl/main.go` | 见下方子命令 |

两个常驻进程都**真实连接依赖**并做启动检查：`MARKET_MYSQL_DSN`、`REDIS_ADDR`/`REDIS_PASSWORD`、`KAFKA_BROKERS`/`SECKILL_TOPIC`、`GOODS_ADDR`；消费者额外使用 `ORDER_ADDR`。Java Trade 现在提供 token 保护的 gRPC OrderService（默认内部端口 9091）；Compose 仍默认把 `ORDER_ADDR` 指向冻结的 `mall-order:9112`，切流必须显式设置 `SECKILL_ORDER_ADDR=trade-service:9091`。API 与消费者均要求合法 `CONTROL_PLANE_TOKEN`，业务 RPC 须且只须一个 `x-control-token`，健康 RPC 保持开放。缺失配置或启动依赖失败会退出；周期检查更新依赖就绪，`/healthz` 不是单纯进程存活。SIGINT/SIGTERM 触发优雅停机，5 秒后强制关闭未完成连接。消费者额外支持 `SECKILL_MANAGED_TASKS=off|on`（缺省 off）：on 时强制 `SECKILL_TRANSPORT=rocketmq`、已注入 managed Redis 且 quote+lease 完整布局校验通过，否则启动前拒绝；on 不解除 policy2 新 Reserve/Persist 的入场门禁。on 时另需 `mall_promotion_deadlines` 只读布局与 DELAY 路由可用，才启动自然截止 worker；缺表/缺路由在监听前拒绝。

gRPC 业务 RPC（`proto/mall/v1/seckill.proto`，经根 `make proto` 生成到 `services/mall-gen/mallv1`）：

- `Buy(activity_id, tenant_id)` → 202 `queued` + 21 字符凭证（`M`+14 位时间戳+6 位序列，即 order_no）；热路径零 MySQL，一次 Lua 完成判重/判库存/扣库存/写 pending。
- `ListActivities()` → 在线活动 + 实时余量 + 商品信息（读侧调 mall-goods）。
- `GetVoucher(voucher, tenant_id)` → `queued|pending_payment|paid|fulfilled|timeout|cancelled`。**`pending_payment` 只在建单 outbox 已完成后返回**，避免客户端拿到尚不存在的 `order_no` 去支付而 404；已履约票据继续同步，退款后转 `cancelled`，不回补秒杀库存。
- `GetBuyerReservation(activity_id, tenant_id)` → 同上凭证视图，BFF 路由 `GET /api/v1/seckill/:id/reservation`，租户只取会话身份。用于原抢购响应丢失或 Kafka 发布未确认后的找回；不重新扣库存、不重发消息，也不将未知 ACK 当成功。按活动/租户查耐久票据与精确 Redis 买家/待处理键，不依赖全局 SCAN。

## 消费者后台循环（`internal/consumer`）

| 循环 | 作用 |
|---|---|
| Kafka 消费 | 逐条 fetch→落库（`seckill_orders` + `sold_stock` + 建单 outbox，单事务）→成功后同步提交；不确定错误保留 pending 重试同一消息 |
| outbox 建单 | 意图行锁下重读最新状态后调 mall-order `CreateSeckillOrder` 建 `kind=3` 订单；失败指数退避，5 次后 quarantine（ERROR 日志为审计源） |
| 超时回补 | 扫描候选→mall-order 权威 `ExpireSeckillOrder` 裁决→原子 `status=timeout`+计数器+restock outbox→restock Lua 幂等回补，**不清买家标记** |
| 状态同步 | 10s 有界键集同步待支付/已支付/已履约票据，权威后续退款转 cancelled；不回补库存 |
| managed 建单租约 | `SECKILL_MANAGED_TASKS=on` 时启用：`seckill_outbox` 行持 30s 租约，claim 短事务提交后**事务外**调 `CreateSeckillOrder`，finish 独立短事务按 owner/generation/lease 围栏；依赖失败独立退避（不占 legacy 5 次毒预算），确定冲突耐久 failed 保留原文 |
| managed 同步/超时 | 独立键集游标覆盖 queued/pending_payment（不套 15 分钟龄期）：权威 `GetState`/`Expire` 在 SQL 锁外；`closed(timeout)` 才授权同事务 `ReturnAllocationUnitTx` 并 guarded 递减已受理 `sold_stock`；paid/fulfilled 在 goods→activity 锁下 reserved--/sold++ 恰一次 |
| managed allocate | `promotion.prepare` relay 到 Java Trade；Trade 以 `go-seckill:<activity>:<allocation>` 稳定 idem key 幂等分配库存并绑定自己的 allocation id，后续建单/活动结束先解析该映射 |
| pending 重发 | 60s 后最多重发 3 次；`pending_tries` 独立计数；有补偿意图的凭证不重发 |
| **自然截止（Task9b1）** | `SECKILL_MANAGED_TASKS=on` 且 RocketMQ 时启用，独立 DELAY topic `mall_promotion_deadlines_v1`/group `mall_promotion_worker_v1`：`mall_promotion_deadlines` 在 Configure 事务内以原 EndAt 注册；单条接收（invisibility 30s）、三阶段各 5s，Stop 成功或原文耐久隔离后才 ACK；>24h 保留 SQL，past-due 走 NORMAL 预约 topic 零延迟唤醒；独立键集补扫缺失注册/到期回执。Stop 的同一 SQL 事务写 `seckill.campaign.end_requested`，relay 重试发布，Java Trade 按 activity+allocation+version 关闭活动桶并归还未售余量 |
| **冲突补偿** | 只处理 `resolve-conflict` 生成的 kind=3 意图：managed `S` 凭证先在 5s 预算内发布稳定 `ACTIVE_CAMPAIGN` `release_requested`，发布失败/未配置生产者则保持 pending；随后按原 pending 快照 compare-delete 回补 1 件，保留买家标记；restocked Set 作稳定标记保证重启后恰好一次。legacy `M` 保持原本地路径 |

## 运维 CLI（`cmd/seckillctl`）

原有运维命令沿用 API 的 `MARKET_MYSQL_DSN`/`REDIS_ADDR`/`REDIS_PASSWORD`；均不连 Kafka/RPC。`managed-drain` 只打开 `MARKET_MYSQL_DSN`，不需要 Redis。

- `managed-drain`：managed → Java authority 的只读切流门禁。仅当 `SECKILL_MANAGED_INGRESS` 归一化后为 `off`、policy2 create outbox（`kind=1 AND status IN (1,3)`）为 0、`S` ticket（`queued|pending_payment`）为 0 时输出 `"ready":true` 并 exit 0；否则 exit 1。配置/SQL/关闭失败 exit 2 且 stdout 为空。两个计数由一条 SQL 的同一快照读取；legacy/restock/done outbox、`M`/paid/fulfilled ticket 不阻塞。完整切流顺序见 [`docs/runbooks/commerce-cutover.md`](../../docs/runbooks/commerce-cutover.md)。
- `warmup|end|status -activity=<id>`：预热、结束、只读状态。Warmup、End 和消费者落库共享数据库活动行锁；End 先关闭入场、检查 pending，再在同一事务中检查活票据和未完成 outbox，SQL ended 提交后才清理。Redis close_owner/incarnation 比较校验拒绝延迟旧关闭或重开；SQL失败保留恢复键并安全关门，重试End收敛，永久closed标记不清除。
- 建单、回补、补偿三类 outbox 执行均在意图行锁下重读最新状态，6秒预算覆盖等锁、外部动作和状态更新。失败动作的退避提交后再返回错误，SQL失败回滚，终态候选在动作前跳过；不能任意将failed改为done。数据库连接丢失后释放锁的时机取决于服务端检测，重放依赖原有外部幂等，不是跨系统原子事务。
- `reconcile [-json]`：**只读**对账，差异 exit 1、错误 exit 2；不自动修复。`SECKILL_RECONCILE_STALE` 默认 `5m` 且必须为正。覆盖 `create_pending`、`compensate_pending`、`restock_pending`、`stale_pending`、`draft_snapshot`（预热 SQL 失败留下的 draft+Redis 快照）、`stock_mismatch` 等类别。`status` 的库存/pending 缺键为 JSON null，`outbox_counts` 按 create_order/restock/compensate × 状态 1/2/3 分布。
- `resolve-conflict -activity=<id> -voucher=<v>`：**唯一**显式、可审计的 BuyerConflict 恢复入口。校验原 pending 快照、同活动/租户的**另一张**耐久票据、该凭证无订单/无建单意图、买家标记归属；通过后写入 kind=3 补偿意图（幂等），由消费者执行回补。任何条件缺失即拒绝且不做任何修改。**不用于超时**（超时走权威过期+restock）。

## 构建

```bash
CGO_ENABLED=0 go build ./services/mall-seckill
CGO_ENABLED=0 go build ./services/mall-seckill/cmd/consumer
CGO_ENABLED=0 go build ./services/mall-seckill/cmd/seckillctl
```

Compose `mall` profile 含 `mall-seckill` 与 `mall-seckill-consumer`；共用 `deploy/docker/mall-service.Dockerfile`，后者以 `CMD=consumer` 选择子入口。秒杀 API gRPC `9113` 不发布到宿主，BFF 在容器服务网络内调用；消费者健康口 `9115` 保留，API 健康口 `9114` 仅供容器内探活。

共享代码布局：

- `internal/store`：MySQL 存储、事务边界、outbox（建单/回补/补偿）、对账、预热/结束。
- `internal/seckill`：Redis Lua（buy/release/restock/warmup/closing/opening/drop/compensate）、key 布局、Kafka producer。
- `internal/app`：gRPC 应用编排（Buy/List/GetVoucher）。
- `internal/consumer`：Kafka 消费与全部后台循环。

进程与服务内边界依据：[R4 spec §13](../../docs/superpowers/specs/2026-11-27-R4-秒杀系统-design.md#13-设计修正2026-11-28preflight-裁定)。

## 交付状态分区（不要混读）

- **代码与隔离回归**：核心链路及六项交付缺口修复已实现；第二轮竞态修复后的统一隔离回归337个顶层用例/730个测试通过事件，完整订单隔离回归83个顶层/160个通过事件，0测试跳过，actual exit0。重点race与真实Redis精确编码探针通过；不把包级无测试项计作被跳过用例。
- **历史冒烟与本轮验证**：六项修复最新私有镜像已更新并核对源码/镜像ID，增强业务 smoke actual exit0/PASS：内部幂等前缀拒绝（含UTF-8重音/组合字符）、响应丢失按活动/会话找回、跨租户隐藏、fulfilled退款同步且不回补库存、权威超时与消费者恢复均通过，fixture精确清理。首次更新遇私有Kafka OOM、首次探针遇Python HTTP头编码不匹配，失败日志保留，修正后重跑通过；原商城未修改。
- **修复后独立复审**：鉴权与凭证恢复、数值编码与前置校验、订单幂等隔离与状态同步三个专项均 APPROVE，未发现本轮修复范围内的已确认残留缺陷。复审为独立静态检查；隔离回归、真实Redis探针与增强smoke是另外执行的验证证据，不将专项批准扩大为无风险保证。下列已披露限制仍保留。
- **第二轮竞态修复**：两个End交错重开、pending向耐久票据交接漏检、并发第五次失败阻断成功收口三项已修复；生命周期与outbox独立静态复审均APPROVE。新私有秒杀API/消费者镜像 `1d8f654-concurrency-fixes-v2` 已核对镜像ID并运行增强smoke通过，增加了pending交接前及待支付订单落库后End拒绝清理的断言，fixture清理完成。首次探针错把CLI拒绝的exit2当exit1，失败证据保留、修正后重跑通过；原12个商城容器未改变。
- **性能状态（单独统计）**：真实 HTTP Do 与已写出等待响应峰值10000已多轮测到；鉴权预热10000次全200。但尚未与 accepted P99<100ms 同轮稳定满足，持续QPS/10min、商品与下单P99未测，只有HPA依赖R3。性能调优暂停，不把漂亮数字当本轮功能修复前提。

## 已知残留风险（已披露，未在本波次修复）

- **M2 凭证/普通订单号命名空间共用**：两者都是 `M+14 位时间戳+6 位序列`，mall-order 以 `order_no` 全局查询。若同秒内普通订单的随机后缀恰好等于某张秒杀凭证，`CreateSeckillOrder` 会因 kind 不匹配持续返回快照冲突，建单 outbox 5 次退避后 quarantine，该票据不再自动收敛（活动也无法 End），只能人工处置。概率约为活跃券数/1e6。修复需改动保留的凭证格式或 mall-order 全局编号协议，超出本波次安全范围；**无自动恢复**。
- **M3 券序列键无 TTL**：`seckill:voucher_seq:{prefix}` 每秒最多一个，`drop.lua` 的 DEL 列表不含它，长期在共享 Redis 上单调累积（无上限、无清理命令）。加 TTL 会与凭证唯一性窗口耦合，需单独设计；**无自动清理**。
- **M6 pending 查询 1000 键预算悬崖**：`GetVoucher` 的读侧回退以 SCAN 遍历全局 `seckill:pending:*`，预算 100 次 SCAN / 1000 键 / 2s；超过即返回可重试的 503（`MALL_50003`，`retryable=true`），**绝不返回 404**；已落库票据走 SQL 不受影响。根治需要 voucher→activity 的持久索引，属未评审的 Redis 全局迁移，本波次不做。容量边界已在 `internal/app/service.go` 常量与注释中标注。

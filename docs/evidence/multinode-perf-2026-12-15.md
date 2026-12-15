# 多节点调度与性能门槛验证（2026-12-15）

**覆盖内容**：Plan 4 Task 8 的多节点边界与本地性能门槛：节点反亲和、真实三节点 Kind 调度、节点 drain 下的零失败、HPA 2→6→2、10 分钟持续商品列表负载、下单延迟、滚动更新期间零 5xx。

**结论**：本地三节点 Kind 集群（1 control-plane + 2 worker，Kubernetes v1.37.0，kind v0.33.0）中，12 个应用 Deployment 与 9 个依赖 Deployment 全部 Ready；每个多副本应用都优先分散到不同节点；drain 一个 worker 时负载 0 失败；商品列表 10 分钟持续负载 0 失败，HPA 在 2→4→6→2 间完整往返；下单与滚动更新期间 0 失败、0 个 5xx。以下所有数字均来自本目录保存的原始报告与日志。

## 集群与部署事实

节点清单见 `docs/evidence/multinode-2026-12-15/nodes.txt`：

| 节点 | 角色 | Kubernetes | 容器运行时 |
|---|---|---|---|
| `my-market-ha-control-plane` | control-plane | v1.37.0 | containerd 2.3.4 |
| `my-market-ha-worker` | worker | v1.37.0 | containerd 2.3.4 |
| `my-market-ha-worker2` | worker | v1.37.0 | containerd 2.3.4 |

- 命名空间 `my-market-smoke` 运行 `deploy/kustomize/overlays/kind` 渲染的 12 个应用 Deployment 与 9 个依赖 Deployment；cert-manager 与 metrics-server 已安装。
- 13 个多副本应用 Deployment（含 trade HPA 基础副本）在 `deploy/kustomize/base/kustomization.yaml` 中通过 JSON6902 patch 声明 preferred `podAntiAffinity`（weight 100，`topologyKey: kubernetes.io/hostname`，按 `app.kubernetes.io/name: <app>` 选择自身）；canary overlay 的 `trade-service-canary` 同样声明。
- `deploy/kustomize/base/spread_test.go` 渲染 dev/canary/kind 三个 overlay，断言每个顶层多副本 Deployment 都带同名的 hostname 反亲和。`go test ./deploy/kustomize/... ./tools/commerce-loadtest -count=1` 通过，见 `unit-and-manifest-tests.log`。
- 负载由命名空间内的 `loadgen` Pod 发起，工具为 `tools/commerce-loadtest`（关闭压缩、固定并发、输出 JSON 状态计数与 p50/p95/p99/max）。

## 调度分散与节点 drain

`placement-under-load.txt` 记录持续负载期间的实际落点：多副本应用分布在至少两个节点上。例如 `trade-service` 6 个副本分布在 `control-plane`（2）、`worker`（2）、`worker2`（2）。

在 75 秒商品列表负载（并发 10）进行中 drain `my-market-ha-worker`：

```
kubectl --context kind-my-market-ha drain my-market-ha-worker \
  --ignore-daemonsets --delete-emptydir-data --force
```

结果见 `drain-first-attempt.log` 与 `drain-first-load-report.txt`：

- worker 上的应用 Pod 全部被逐出并在其余节点重建，12 个应用 Deployment 恢复 Ready；
- 负载完成 **834,688** 次请求，QPS **11,129.1**，p50 **0.6 ms**、p95 **2.3 ms**、p99 **4.3 ms**、max **316.4 ms**；
- `failures=0`、`transport_errors=0`，状态全部为 `200: 834688`。

## HPA 扩缩容

`hpa-sustained-timeline.log` 记录 10 分钟持续负载期间的副本数、就绪数、CPU 利用率与节点落点：从 2 个就绪副本开始，约 1 分钟内扩到 6 个并保持 6/6 Ready，Pod 同时落在三个节点上。首次扩到 6 后的空闲缩容记录在 `hpa-scaledown-first-cycle.log`：CPU 回落后从 6/6 缩回 2/2（21:53:24），没有低于 `minReplicas: 2`。

## 10 分钟持续商品列表负载

`product-list-sustained-10m.json` 与 `hpa-sustained-timeline.log`：

- 目标：`GET http://trade-service:8080/api/catalog/products`，并发 10，持续 600 秒；
- 结果：completed **8,084,512** / planned **8,084,512**，QPS **13,474.2**，p50 **0.594 ms**、p95 **1.319 ms**、p99 **2.67 ms**、max **187.121 ms**；状态全部 `200`，`failures=0`、`transport_errors=0`。

## 下单延迟

`order-checkout-60s.json`：

- 目标：`POST http://trade-service:8080/api/checkout`，并发 2，持续 60 秒，每次请求带唯一 `operationId`，携带买家 Bearer token；
- 结果：completed **6,035** / planned **6,035**，状态全部 `201`，`failures=0`、`transport_errors=0`，QPS **100.6**，p50 **17.8 ms**、p95 **32.0 ms**、p99 **43.9 ms**、max **102.0 ms**。负载期间 6 个副本内存峰值 **514 MiB**（`order-checkout-memory-watch.log`），低于 768 MiB 限额，`Restart Count` 全程为 0；产生的 outbox 行全部变为 `SENT`。

## 滚动更新期间零 5xx

`product-list-rolling-update.json` 与 `rolling-update.log`：

- 在商品列表负载进行中执行 `kubectl -n my-market-smoke rollout restart deployment/trade-service` 并等待 `rollout status` 完成；
- 负载报告：completed **670,687** / planned **670,687**，状态全部 `200`，`failures=0`、`transport_errors=0`，QPS **8,942.4**，p50 **0.7 ms**、p95 **2.6 ms**、p99 **6.2 ms**、max **155.9 ms**；
- `rollout status` 输出：`deployment "trade-service" successfully rolled out`（14:26:51Z 发起 restart，14:27:12Z 完成，6/6 新副本 Ready）。

## 性能门槛判定

本地验收门槛与结果：

| 门槛 | 目标 | 实测 | 结论 |
|---|---|---|---|
| 持续商品列表负载错误率 | 0 失败 / 0 5xx | 0 失败 / 0 5xx（8,084,512 请求） | 通过 |
| 持续商品列表 p99 | < 500 ms | 2.67 ms | 通过 |
| 下单错误率 | 0 失败 / 0 5xx | 0 失败 / 0 5xx（6,035 请求） | 通过 |
| 下单 p99 | < 1000 ms | 43.9 ms | 通过 |
| 滚动更新期间错误 | 0 失败 / 0 5xx | 0 失败 / 0 5xx（670,687 请求） | 通过 |
| HPA 往返 | 2→6→2，全程 Ready | 2→4→6，空闲 6→2 | 通过 |
| 节点 drain | 负载 0 失败且副本恢复 Ready | 834,688 请求 0 失败 | 通过 |

## 压测暴露并修复的运行缺陷

首轮下单压测（`order-checkout-oom-first-attempt.json`）产生 3,833 个 `201` 与 6 个连接 EOF，6 个 trade Pod 全部因 512 MiB 内存限额被 OOMKilled（exit 137）。定位到三处叠加原因，并在本轮内修复：

1. **JVM 堆占满内存限额。** `java-service.Dockerfile` 原为 `-XX:MaxRAMPercentage=75`，512 MiB 限额下堆可达 384 MiB，留给元空间、线程栈和 RocketMQ 客户端 native 内存的空间不足。改为 `-XX:MaxRAMPercentage=50`，并由 `TestJavaImageHeapLeavesNativeHeadroom` 固定；trade-service 内存 limit 调到 `768Mi`，下单压测中 6 副本峰值 514 MiB、0 重启。
2. **RocketMQ 客户端日志目录只读。** 5.x 客户端写 `${user.home}/logs/rocketmq`，只读根文件系统下初始化失败，导致每次 outbox 重试都重建 producer。`deployment-trade.yaml` 与 canary 增加可写 `emptyDir` 挂载 `/home/app/logs`，`TestTradeRocketMqLogDirectoryIsWritable` 固定渲染结果。
3. **producer 构建失败无退避。** `LazyRocketMqClient` 在构建失败后缓存失败结果并暂停 5 秒再重试，`LazyRocketMqClientTest` 验证 3 次发送只触发 1 次构建、5 秒后恢复。Kind 初始化 Job 的 `scripts/rocketmq-local-init.sh` 也会在 broker 未就绪时重试并在最终失败时退出非 0；更新 ConfigMap 后重跑 `rocketmq-init` 输出 `RMQ_LOCAL_INIT_EXIT=0`（`rocketmq-init-rerun.log`）。

修复后 trade-service outbox 事件全部变为 `SENT`，60 秒下单压测与 75 秒滚动更新压测均 0 失败、0 重启。

## 边界与未证明项

- Kind 三个节点运行在同一台宿主机 Docker 网络中，证明的是真实 Kubernetes 调度、drain、HPA 与并发行为，不代表跨物理机网络延迟或磁盘独立性。
- 依赖组件（MySQL、Kafka、ClickHouse、Redis、RocketMQ、Keycloak）在 Kind 中仍为单副本 smoke 拓扑，无持久卷；高可用与故障切换边界见 `docs/evidence/plan4/chaos/`。
- 负载由集群内 Pod 发起，测量的是服务处理链路（HTTP、鉴权、数据库），不包含外部公网、TLS 终止或浏览器开销。
- 商品列表读请求与下单写请求共用同一 trade-service HPA；下单测试使用本地种子库存（`inventory_ledger` 普通可售库存 999,999），结果反映本地 Kind 资源限额与 6 副本水平下的表现。
- 压测工具与证据文件不包含任何 token、密码或测试账号凭据。
